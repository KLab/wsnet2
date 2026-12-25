package common

const (
	HostStatusStarting = 0
	HostStatusRunning  = 1
	HostStatusClosing  = 2

	RoomIdLen     = 32
	RoomIdPattern = "^[0-9a-f]{32}$"

	// MaxBlockedIds : クライアントが送信できるマッチング拒否ユーザの上限数.
	// 異常なリクエストを弾くためのもので、アプリの仕様としての上限はアプリ側で検証する.
	MaxBlockedIds = 1000
)
