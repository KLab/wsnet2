using System;
using System.Collections.Concurrent;
using System.Diagnostics;
using System.Net.Sockets;
using System.Net.WebSockets;
using System.Reflection;
using System.Security.Cryptography;
using System.Threading.Tasks;
using System.Threading;

namespace WSNet2
{
    class Connection
    {
        /// <summary>受信バッファ拡張単位</summary>
        /// <remarks>Ethernet frame payload size</remarks>
        const int EvBufExpandSize = 1500;

        /// <summary>Closeメッセージを送り返すときのタイムアウト</summary>
        /// <remarks>サーバ側のconn.Close()までの猶予時間に合わせる</remarks>
        const int SendCloseTimeout = 3000;

        static AuthDataGenerator authgen = new AuthDataGenerator();

        public MsgPool msgPool { get; private set; }

        CancellationTokenSource canceller;
        DateTime reconnectLimit;
        Exception reconnectLimitException;

        Room room;
        string appId;
        string clientId;

        Uri uri;
        string authKey;
        HMAC hmac;
        volatile int pingInterval;
        volatile uint lastPingTime;
        CancellationTokenSource pingerDelayCanceller;

        TaskCompletionSource<Task> senderTaskSource;
        TaskCompletionSource<Task> pingerTaskSource;
        readonly object senderLock;

        BlockingCollection<byte[]> evBufPool;
        uint evSeqNum;

        Logger logger;

        class WebSockConn : IDisposable
        {
            ClientWebSocket client;
            SemaphoreSlim sendSemaphore;
            volatile bool closed;

            public WebSockConn(ClientWebSocket client)
            {
                this.client = client;
                this.sendSemaphore = new SemaphoreSlim(1, 1);
                this.closed = false;
            }

            public void Dispose()
            {
                client.Dispose();
            }

            public Task<WebSocketReceiveResult> ReceiveAsync(ArraySegment<byte> seg, CancellationToken ct)
            {
                return client.ReceiveAsync(seg, ct);
            }

            public async Task Send(ArraySegment<byte> msg, CancellationToken ct)
            {
                if (closed)
                {
                    // SendCloseがsemaphore握りっぱなしになる対策で先にチェック
                    // ここすり抜けてsemaphore待ってしまったらご愁傷さま……
                    return;
                }

                await sendSemaphore.WaitAsync(ct);
                try
                {
                    if (closed)
                    {
                        return;
                    }

                    await client.SendAsync(msg, WebSocketMessageType.Binary, true, ct);
                }
                finally
                {
                    sendSemaphore.Release();
                }
            }

            public async Task SendClose(string msg, CancellationToken ct)
            {
                await sendSemaphore.WaitAsync(ct);
                try
                {
                    if (closed)
                    {
                        return;
                    }

                    closed = true;

                    await WithTimeout(SendCloseTimeout, client.CloseAsync(WebSocketCloseStatus.NormalClosure, msg, ct));
                }
                catch
                {
                    client.Abort();
                    throw;
                }
                finally
                {
                    sendSemaphore.Release();
                }
            }
        }

        /// <summary>
        ///   コンストラクタ
        /// </summary>
        public Connection(Room room, string clientId, HMAC hmac, JoinedRoom joined, Logger logger)
        {
            this.logger = logger;
            this.canceller = new CancellationTokenSource();
            this.reconnectLimit = DateTime.Now.AddSeconds(room.ClientDeadline);
            this.reconnectLimitException = null;
            this.room = room;
            this.appId = joined.roomInfo.appId;
            this.clientId = clientId;
            this.uri = new Uri(joined.url);
            this.authKey = joined.authKey;
            this.hmac = hmac;
            this.pingInterval = calcPingInterval(room.ClientDeadline);
            this.pingerDelayCanceller = new CancellationTokenSource();
            this.senderLock = new object();

            this.evSeqNum = 0;
            this.evBufPool = new BlockingCollection<byte[]>(
                new ConcurrentStack<byte[]>(), WSNet2Settings.EvPoolSize);
            for (var i = 0; i < WSNet2Settings.EvPoolSize; i++)
            {
                evBufPool.Add(new byte[WSNet2Settings.EvBufInitialSize]);
            }

            this.msgPool = new MsgPool(WSNet2Settings.MsgPoolSize, WSNet2Settings.MsgBufInitialSize, hmac);
        }

        /// <summary>
        ///   強制切断
        /// </summary>
        public void Cancel()
        {
            canceller.Cancel();
            logger?.Debug("connection canceled");
        }

        /// <summary>
        ///   websocket接続をはじめる
        /// </summary>
        /// <remarks>
        ///   <para>
        ///     NormalClosure or EndpointUnavailable まで自動再接続する
        ///     もしくはクライアントからの強制切断
        ///   </para>
        /// </remarks>
        public async Task Start()
        {
            bool connected = false;
            int reconnection = 0;

            while (true)
            {
                Exception lastException;
                var retryInterval = Task.Delay(WSNet2Settings.RetryIntervalMilliSec);

                if (canceller.IsCancellationRequested)
                {
                    return;
                }

                using var cts = CancellationTokenSource.CreateLinkedTokenSource(canceller.Token);

                // Receiverの中でEvPeerReadyを受け取ったらSender/Pingerを起動する
                // SenderのTaskをawaitしたいのでこれで受け取る
                senderTaskSource = new TaskCompletionSource<Task>(TaskCreationOptions.RunContinuationsAsynchronously);
                pingerTaskSource = new TaskCompletionSource<Task>(TaskCreationOptions.RunContinuationsAsynchronously);

                var receiverTask = Task.CompletedTask;

                try
                {
                    using var ws = await Connect(cts.Token);
                    connected = true;
                    room.ConnectionStateChanged(true);

                    receiverTask = Task.Run(async () => await Receiver(ws, cts.Token));
                    await await Task.WhenAny(
                        receiverTask,
                        Task.Run(async () => await await senderTaskSource.Task),
                        Task.Run(async () => await await pingerTaskSource.Task));

                    // finish task without exception: unreconnectable. don't retry.
                    return;
                }
                catch (Exception e)
                {
                    logger?.Warning(e, "connection exception: {0}", e);
                    // retry
                    lastException = e;
                }
                finally
                {
                    senderTaskSource.TrySetCanceled();
                    pingerTaskSource.TrySetCanceled();
                    lock (senderLock)
                    {
                        cts.Cancel();
                    }
                    if (connected)
                    {
                        connected = false;
                        room.ConnectionStateChanged(false);
                    }
                }

                if (canceller.IsCancellationRequested)
                {
                    return;
                }

                room.handleError(lastException);

                await retryInterval;

                try
                {
                    await receiverTask; // recconectLimitへの書き込みがなくなるのを待つ
                }
                catch { }

                if (reconnectLimitException != null)
                {
                    // 再接続時間切れの次の試行で失敗したら終わり
                    throw new AggregateException($"Gave up on Reconnection", reconnectLimitException, lastException);
                }

                if (DateTime.Now > reconnectLimit)
                {
                    // 再接続時間切れしてももう一回試す
                    reconnectLimitException = lastException;
                }

                reconnection++;
                logger?.Info("reconnect now:{0}, limit:{1}, count:{2}", DateTime.Now, reconnectLimit, reconnection);
            }
        }

        /// <summary>
        ///   Room.handleEvent()に渡したEventを使い終わったら返却する.
        /// </summary>
        public void ReturnEventBuffer(Event ev)
        {
            if (ev.BufferArray != null)
            {
                evBufPool.Add(ev.BufferArray);
            }
        }

        /// <summary>
        ///   Ping間隔を更新する
        /// </summary>
        public void UpdatePingInterval(uint deadline)
        {
            var canceller = pingerDelayCanceller;

            pingInterval = calcPingInterval(deadline);
            pingerDelayCanceller = new CancellationTokenSource();

            canceller.Cancel();
        }

        /// <summary>
        ///   Websocketで接続する
        /// </summary>
        private async Task<WebSockConn> Connect(CancellationToken ct)
        {
            var ws = new ClientWebSocket();
            var authdata = authgen.GenerateBearer(authKey, clientId);
            ws.Options.SetRequestHeader("Authorization", authdata);
            ws.Options.SetRequestHeader("Wsnet2-App", appId);
            ws.Options.SetRequestHeader("Wsnet2-User", clientId);
            ws.Options.SetRequestHeader("Wsnet2-LastEventSeq", evSeqNum.ToString());
            ws.Options.AddSubProtocol("wsnet2");

            logger?.Info("connecting to {0}", uri);
            NetworkInformer.OnRoomConnectRequest(room, uri.AbsoluteUri);
            try
            {
                await WithTimeout(WSNet2Settings.ConnectTimeoutMilliSec, ws.ConnectAsync(uri, ct));
            }
            catch (Exception)
            {
                ws.Abort();
                ws.Dispose();
                throw;
            }
            SetTcpNoDelay(ws);

            logger?.Info("connected");
            return new WebSockConn(ws);
        }

        /// <summary>
        ///   Event受信ループ
        /// </summary>
        private async Task Receiver(WebSockConn ws, CancellationToken ct)
        {
            try
            {
                while (true)
                {
                    ct.ThrowIfCancellationRequested();
                    var ev = await ReceiveEvent(ws, ct);

                    this.reconnectLimit = DateTime.Now.AddSeconds(room.ClientDeadline);
                    this.reconnectLimitException = null;

                    if (ev.IsRegular)
                    {
                        if (ev.SequenceNum != evSeqNum + 1)
                        {
                            evBufPool.Add(ev.BufferArray);
                            throw new Exception($"invalid event sequence number: {ev.SequenceNum} wants {evSeqNum + 1}");
                        }

                        evSeqNum++;
                    }

                    switch (ev.Type)
                    {
                        case EvType.Closed:
                            // 正常終了。もう再接続しない。
                            room.handleEvent(ev);
                            return;

                        case EvType.PeerReady:
                            var evpr = ev as EvPeerReady;
                            logger?.Info("receive peer-ready: lastMsgSeqNum={0}", evpr.LastMsgSeqNum);
                            var sender = Task.Run(async () => await Sender(ws, evpr.LastMsgSeqNum + 1, ct));
                            var pinger = Task.Run(async () => await Pinger(ws, ct));
                            senderTaskSource.TrySetResult(sender);
                            pingerTaskSource.TrySetResult(pinger);
                            break;
                        case EvType.Pong:
                            onPong(ev as EvPong);
                            room.handleEvent(ev);
                            break;
                        default:
                            room.handleEvent(ev);
                            break;
                    }
                }
            }
            catch (OperationCanceledException)
            {
                // ctのキャンセルはループを抜けて終了
            }
        }

        /// <summary>
        ///   Eventの受信
        /// </summary>
        private async Task<Event> ReceiveEvent(WebSockConn ws, CancellationToken ct)
        {
            var buf = evBufPool.Take(ct);
            try
            {
                var pos = 0;
                while (true)
                {
                    var seg = new ArraySegment<byte>(buf, pos, buf.Length - pos);
                    var ret = await await WithTimeout(WSNet2Settings.ReceiveTimeoutMilliSec, ws.ReceiveAsync(seg, ct));

                    if (ret.MessageType == WebSocketMessageType.Close)
                    {
                        await ws.SendClose(ret.CloseStatusDescription, ct);

                        switch (ret.CloseStatus)
                        {
                            case WebSocketCloseStatus.NormalClosure:
                            case WebSocketCloseStatus.EndpointUnavailable: // server: CloseGoingAway
                                // unreconnectable states.
                                evBufPool.Add(buf);
                                return new EvClosed(ret.CloseStatusDescription);
                            default:
                                throw new Exception("ws status:(" + ret.CloseStatus.Value + ") " + ret.CloseStatusDescription);
                        }
                    }

                    pos += ret.Count;
                    if (ret.EndOfMessage)
                    {
                        break;
                    }

                    // バッファの空きが少ないときは拡張して続きを受信
                    if (buf.Length - pos < EvBufExpandSize)
                    {
                        var expandSize = (buf.Length < EvBufExpandSize) ? buf.Length : EvBufExpandSize;
                        Array.Resize(ref buf, buf.Length + expandSize);
                    }
                }

                var ev = Event.Parse(new ArraySegment<byte>(buf, 0, pos));
                NetworkInformer.OnRoomReceive(room, pos, ev);
                return ev;
            }
            catch (Exception)
            {
                evBufPool.Add(buf);
                throw;
            }
        }

        /// <summary>
        ///   Msg送信ループ
        /// </summary>
        /// <param name="seqNum">開始Msg通し番号</param>
        /// <param name="ct">ループ停止するトークン</param>
        private async Task Sender(WebSockConn ws, int seqNum, CancellationToken ct)
        {
            try
            {
                while (true)
                {
                    if (!msgPool.Wait(ct))
                    {
                        // ctがキャンセルされているとき falseが返るので終了
                        return;
                    }

                    while (true)
                    {
                        ArraySegment<byte>? msg;
                        lock (senderLock)
                        {
                            // ctのキャンセルで終了, キャンセル後にmsgPool.Takeしない
                            if (ct.IsCancellationRequested)
                            {
                                return;
                            }

                            msg = msgPool.Take(seqNum);
                        }

                        if (!msg.HasValue)
                        {
                            break;
                        }

                        NetworkInformer.OnRoomSend(room, msg.Value);
                        await ws.Send(msg.Value, ct);
                        seqNum++;
                    }
                }
            }
            finally
            {
                // 未送信Msgが残っていても新しいSenderが処理できるように通知する
                // 空振りだったとしてもTakeがnullを返すだけなので無害
                msgPool.Notify();
            }
        }

        /// <summary>
        ///   Ping送信ループ
        /// </summary>
        private async Task Pinger(WebSockConn ws, CancellationToken ct)
        {
            var msg = new MsgPing(hmac);

            while (true)
            {
                if (ct.IsCancellationRequested)
                {
                    return; // ctのキャンセルで終了
                }

                var interval = Task.Delay(pingInterval, pingerDelayCanceller.Token);
                var time = (uint)msg.SetTimestamp();
                lastPingTime = time;
                NetworkInformer.OnRoomSend(room, msg.Value);
                await ws.Send(msg.Value, ct);
                try
                {
                    await interval;
                    // 対応するPongが返ってきていたらlastPingTimeは書き換わっている
                    if (lastPingTime == time)
                    {
                        throw new Exception("Pong unreceived");
                    }
                }
                catch (TaskCanceledException)
                {
                    // pingerDelayCancellerによるcancelは無視
                }
            }
        }

        /// <summary>
        ///   Pong受信時の処理
        /// </summary>
        /// <remarks>
        ///   <para>
        ///     lastPingTimeのPingに対応するPongを受け取ったらlastPingTimeを異なる値に変更
        ///   </para>
        /// </remarks>
        private void onPong(EvPong ev)
        {
            var time = (uint)ev.PingTimestamp;
            if (lastPingTime == time)
            {
                lastPingTime ^= uint.MaxValue;
            }
        }

        /// <summary>
        ///   サーバから通知されたdeadline(秒)からPing間隔(ミリ秒)を計算
        /// </summary>
        /// <remarks>
        ///   <para>
        ///     旧wsnetではdeadlineは通常25秒、Ping間隔は5秒固定だったので、
        ///     deadline/5を基準として最大最小間隔を超えない値にする。
        ///   </para>
        /// </remarks>
        private int calcPingInterval(uint deadline)
        {
            var ms = (int)deadline * 1000 / 5;
            return (ms < WSNet2Settings.MinPingIntervalMilliSec) ? WSNet2Settings.MinPingIntervalMilliSec
                : (ms > WSNet2Settings.MaxPingIntervalMilliSec) ? WSNet2Settings.MaxPingIntervalMilliSec : ms;
        }

        /// <summary>
        ///   明示的なタイムアウトを付けてタスクを実行
        /// </summary>
        /// <remarks>
        ///   ネットワーク周りはOS・実装依存でCancellationTokenを渡しても
        ///   ブロックしたまま返らないことがあるため、Task.Delayで明示的に打ち切る。
        /// </remarks>
        private static async Task<T> WithTimeout<T>(int timeoutMilliSec, T task) where T : Task
        {
            var cts = new CancellationTokenSource();
            if (await Task.WhenAny(task, Task.Delay(timeoutMilliSec, cts.Token)) != task)
            {
                throw new TimeoutException($"timeout ({timeoutMilliSec}ms)");
            }

            await task; // 元taskで例外が発生していたらthrowするためawait
            cts.Cancel(); // 正常終了時にTask.Delayも終了させる
            return task;
        }

        /// <summary>
        /// TCP_NODELAYを有効にする
        /// </summary>
        /// UnityのC# (.NET Framework/.NET Standard 2.1) ではデフォルト無効のため。
        /// <remarks>
        /// ClientWebSocketからTCPのSocketにアクセスする手段がないためReflectionを使います
        /// </remarks>
        [Conditional("NET_4_6"), Conditional("NET_STANDARD_2_0")]
        private void SetTcpNoDelay(ClientWebSocket ws)
        {
            var fieldChain = new string[]{
                "_innerWebSocket", // System.Net.WebSockets.WebSocketHandle
                "_webSocket",      // System.Net.WebSockets.ManagedWebSocket
                "_stream",         // System.Net.Sockets.NetworkStream
                "_streamSocket",   // System.Net.Sockets.Socket
            };

            object obj = ws;
            foreach (var fieldName in fieldChain)
            {
                var type = obj.GetType();
                var field = type.GetField(fieldName, BindingFlags.NonPublic | BindingFlags.Instance);
                if (field == null)
                {
                    logger?.Warning("Field not found: {0}.{1}", type, fieldName);
                    return;
                }

                obj = field.GetValue(obj);
                if (obj == null)
                {
                    logger?.Warning("Field value is null: {0}.{1}", type, fieldName);
                    return;
                }
            }

            var socket = obj as Socket;
            if (socket == null)
            {
                logger?.Warning("object is not a Socket: {0}", obj.GetType());
                return;
            }

            socket.NoDelay = true;
            logger?.Info("TCP_NODELAY = {0}", socket.NoDelay);
        }

#if UNITY_EDITOR
        [UnityEditor.InitializeOnEnterPlayMode]
        static void InitializePlayMode()
        {
            UnityEditor.EditorApplication.playModeStateChanged += OnPlayModeStateChanged;
        }

        static void OnPlayModeStateChanged(UnityEditor.PlayModeStateChange state)
        {
            if (state == UnityEditor.PlayModeStateChange.ExitingEditMode)
            {
                authgen = new AuthDataGenerator();
                UnityEditor.EditorApplication.playModeStateChanged -= OnPlayModeStateChanged;
            }
        }
#endif
    }
}
