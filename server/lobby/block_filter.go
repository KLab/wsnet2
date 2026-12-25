package lobby

import (
	"context"
	"slices"

	"github.com/jmoiron/sqlx"
	"golang.org/x/xerrors"

	"wsnet2/common"
)

// memberFilter : 部屋にいるPlayerと、その拒否リストを合わせたもの (room_member_filterテーブル)
type memberFilter struct {
	rev     uint32
	players []string
	blocked map[string]struct{}
}

// selectMemberFilters : 指定した部屋のmemberFilterをDBから取得する. 既に消えた部屋のものは含まれない.
func selectMemberFilters(ctx context.Context, db *sqlx.DB, roomIds []string) (map[string]*memberFilter, error) {
	if len(roomIds) == 0 {
		return nil, nil
	}
	sql, params, err := sqlx.In("SELECT room_id, rev, players, blocked FROM room_member_filter WHERE room_id IN (?)", roomIds)
	if err != nil {
		return nil, xerrors.Errorf("sqlx.In: %w", err)
	}
	var rows []struct {
		RoomId  string                    `db:"room_id"`
		Rev     uint32                    `db:"rev"`
		Players common.StringList[string] `db:"players"`
		Blocked common.StringList[string] `db:"blocked"`
	}
	if err := db.SelectContext(ctx, &rows, sql, params...); err != nil {
		return nil, xerrors.Errorf("select room_member_filter: %w", err)
	}
	members := make(map[string]*memberFilter, len(rows))
	for _, r := range rows {
		members[r.RoomId] = &memberFilter{r.Rev, r.Players, toSet(r.Blocked)}
	}
	return members, nil
}

// blockFilter : ユーザと部屋にいるPlayerとの拒否関係を判定する
type blockFilter struct {
	members map[string]*memberFilter // key: room id
	userId  string
	blocked map[string]struct{}
}

func newBlockFilter(members map[string]*memberFilter, userId string, blockedIds []string) *blockFilter {
	return &blockFilter{members, userId, toSet(blockedIds)}
}

// isBlocked : ユーザと部屋にいるPlayerの間に拒否関係があるか. nilのときは判定しない.
func (f *blockFilter) isBlocked(roomId string) bool {
	if f == nil {
		return false
	}
	m, ok := f.members[roomId]
	if !ok {
		return false
	}
	// 既に部屋にいる場合は拒否関係があっても再入室できる
	if slices.Contains(m.players, f.userId) {
		return false
	}
	if _, ok := m.blocked[f.userId]; ok {
		return true
	}
	return slices.ContainsFunc(m.players, func(p string) bool {
		_, ok := f.blocked[p]
		return ok
	})
}

func toSet(ids []string) map[string]struct{} {
	s := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		s[id] = struct{}{}
	}
	return s
}
