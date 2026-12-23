package game

import (
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"google.golang.org/grpc/codes"

	"wsnet2/binary"
	"wsnet2/log"
	"wsnet2/pb"
)

// newTestRoom : MsgLoopやroomInfoUpdaterを動かさずにmsgXxxを直接呼び出すためのRoom
func newTestRoom(t *testing.T, master string, blocked ...string) *Room {
	repo, _ := newTestRepo(t)
	r := &Room{
		RoomInfo: &pb.RoomInfo{
			Id: "room1", AppId: "testing", HostId: 1,
			Joinable: true, Watchable: true, MaxPlayers: 3, Players: 1,
		},
		repo:     repo,
		conf:     repo.conf,
		deadline: time.Minute,
		msgCh:    make(chan Msg, RoomMsgChSize),
		done:     make(chan struct{}),
		players:  make(map[ClientID]*Client),
		watchers: make(map[ClientID]*Client),
		lastMsg:  make(binary.Dict),
		logger:   log.Get(log.NOLOG),

		chRoomInfo: make(chan struct{}, 1),
	}
	jch, ech := make(chan *JoinedInfo, 1), make(chan ErrorWithCode, 1)
	r.msgCreate(&MsgCreate{&pb.ClientInfo{Id: master}, "", blocked, jch, ech})
	select {
	case err := <-ech:
		t.Fatalf("msgCreate: %+v", err)
	case <-jch:
	}
	return r
}

func join(r *Room, id string, blocked ...string) ErrorWithCode {
	jch, ech := make(chan *JoinedInfo, 1), make(chan ErrorWithCode, 1)
	r.msgJoin(&MsgJoin{&pb.ClientInfo{Id: id}, "", blocked, jch, ech})
	select {
	case err := <-ech:
		return err
	case <-jch:
		return nil
	}
}

func watch(r *Room, info *pb.ClientInfo, blocked ...string) (*JoinedInfo, ErrorWithCode) {
	jch, ech := make(chan *JoinedInfo, 1), make(chan ErrorWithCode, 1)
	r.msgWatch(&MsgWatch{info, "", blocked, jch, ech})
	select {
	case err := <-ech:
		return nil, err
	case joined := <-jch:
		return joined, nil
	}
}

func checkJoined(t *testing.T, err ErrorWithCode) {
	t.Helper()
	if err != nil {
		t.Fatalf("join failed: %+v", err)
	}
}

func checkBlocked(t *testing.T, err ErrorWithCode) {
	t.Helper()
	if err == nil {
		t.Fatalf("join must be blocked")
	}
	if err.Code() != codes.FailedPrecondition || !err.IsNormal() {
		t.Fatalf("code=%v normal=%v, wants %v normal", err.Code(), err.IsNormal(), codes.FailedPrecondition)
	}
}

func checkFilter(t *testing.T, r *Room, rev uint32, players, blocked []ClientID) {
	t.Helper()
	want := &memberFilter{RoomID: "room1", HostID: 1, Rev: rev, Players: players, Blocked: blocked}
	if diff := cmp.Diff(want, r.lastFilter); diff != "" {
		t.Fatalf("lastFilter (-want +got):\n%s", diff)
	}
}

func TestJoinBlocked(t *testing.T) {
	r := newTestRoom(t, "master", "bad")

	checkBlocked(t, join(r, "bad"))               // 部屋のPlayerが拒否
	checkBlocked(t, join(r, "p1", "x", "master")) // 入室者が拒否
	if r.lastFilter != nil {
		t.Fatalf("filter must not be updated: %v", r.lastFilter)
	}

	checkJoined(t, join(r, "p1", "p2", "bad"))
	checkFilter(t, r, 1, []ClientID{"master", "p1"}, []ClientID{"bad", "p2"})
	checkBlocked(t, join(r, "p2")) // master以外のPlayerの拒否も有効

	// 満室でも拒否を優先
	checkJoined(t, join(r, "p3"))
	checkBlocked(t, join(r, "bad"))
	if err := join(r, "p4"); err == nil || err.Code() != codes.ResourceExhausted {
		t.Fatalf("join = %v, wants room full", err)
	}
}

func TestRejoinReplacesBlocked(t *testing.T) {
	r := newTestRoom(t, "master")
	checkJoined(t, join(r, "p1", "p2"))
	checkJoined(t, join(r, "p3"))

	// 部屋にいる人を拒否していても再入室はでき、リストが差し替わる
	checkJoined(t, join(r, "p1", "p3", "p4"))
	checkFilter(t, r, 3, []ClientID{"master", "p1", "p3"}, []ClientID{"p3", "p4"})
	if len(r.players) != 3 {
		t.Fatalf("players = %v, wants 3", len(r.players))
	}
}

func TestLeaveRemovesBlocked(t *testing.T) {
	r := newTestRoom(t, "master", "bad")
	checkJoined(t, join(r, "p1", "p2"))

	r.msgLeave(&MsgLeave{Sender: r.players["master"]})
	checkFilter(t, r, 2, []ClientID{"p1"}, []ClientID{"p2"})
	checkJoined(t, join(r, "bad"))
	checkBlocked(t, join(r, "p2"))
}

func TestWatchBlocked(t *testing.T) {
	r := newTestRoom(t, "master", "bad")

	_, err := watch(r, &pb.ClientInfo{Id: "bad"}) // 部屋のPlayerが拒否
	checkBlocked(t, err)
	_, err = watch(r, &pb.ClientInfo{Id: "w1"}, "master") // 観戦者が拒否
	checkBlocked(t, err)
	_, err = watch(r, &pb.ClientInfo{Id: "w1"}, "other")
	checkJoined(t, err)

	// 観戦者のリストは部屋に反映しない
	checkJoined(t, join(r, "other"))
	checkFilter(t, r, 1, []ClientID{"master", "other"}, []ClientID{"bad"})
}

func TestBlockedIdsOnlyToHub(t *testing.T) {
	r := newTestRoom(t, "master", "a")
	watch := func(info *pb.ClientInfo) *JoinedInfo {
		joined, err := watch(r, info)
		if err != nil {
			t.Fatalf("msgWatch: %+v", err)
		}
		return joined
	}

	hub := watch(&pb.ClientInfo{Id: "hub", IsHub: true})
	if b := hub.BlockLists; len(b) != 1 || b[0].PlayerId != "master" || !slices.Equal(b[0].BlockedIds, []string{"a"}) {
		t.Fatalf("BlockLists = %v", b)
	}
	watcher := watch(&pb.ClientInfo{Id: "watcher"})
	if b := watcher.BlockLists; b != nil {
		t.Fatalf("watcher must not receive blocked ids: %v", b)
	}

	checkJoined(t, join(r, "p1", "b"))
	checkJoined(t, join(r, "p1", "c"))
	for _, test := range []struct {
		client *Client
		want   [][]string
	}{
		{hub.Client, [][]string{{"b"}, {"c"}}},
		{watcher.Client, [][]string{nil, nil}},
		{r.players["master"], [][]string{nil, nil, nil}}, // 自身のEvJoinedを含む
	} {
		evs, err := test.client.evbuf.Read(0)
		if err != nil {
			t.Fatal(err)
		}
		var got [][]string
		for _, ev := range evs {
			_, blocked, err := binary.SplitBlockedIds(ev)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, blocked)
		}
		if diff := cmp.Diff(test.want, got); diff != "" {
			t.Errorf("%v (-want +got):\n%s", test.client.Id, diff)
		}
	}
}
