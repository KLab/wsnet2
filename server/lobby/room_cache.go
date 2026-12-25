package lobby

import (
	"context"
	"maps"
	"sync"
	"time"

	"github.com/jmoiron/sqlx"

	"wsnet2/binary"
	"wsnet2/log"
	"wsnet2/pb"
)

type roomCacheQuery struct {
	sync.Mutex
	db     *sqlx.DB
	expire time.Duration
	query  string
	args   []interface{}

	lastUpdated time.Time
	result      []*pb.RoomInfo
	members     map[string]*memberFilter
	props       []binary.Dict
	lastError   error
}

func newRoomCacheQuery(db *sqlx.DB, expire time.Duration, sql string, args ...interface{}) *roomCacheQuery {
	return &roomCacheQuery{
		db:     db,
		expire: expire,
		query:  sql,
		args:   args,
	}
}

// do : 部屋の一覧をキャッシュまたはDBから取得する.
// 戻り値は複数のリクエストで共有されるため、変更してはならない.
func (q *roomCacheQuery) do(ctx context.Context) ([]*pb.RoomInfo, []binary.Dict, map[string]*memberFilter, error) {
	q.Lock()
	defer q.Unlock()

	now := time.Now()

	if q.lastUpdated.Add(q.expire).After(now) {
		return q.result, q.props, q.members, q.lastError
	}

	var rows []struct {
		*pb.RoomInfo
		MemberRev *uint32 `db:"member_rev"`
	}
	err := q.db.SelectContext(ctx, &rows, q.query, q.args...)
	if err != nil {
		q.result = nil
		q.lastError = err
		return nil, nil, nil, err
	}

	// memberFilterは大きいので、変更のあった部屋のものだけDBから取得する
	rooms := make([]*pb.RoomInfo, 0, len(rows))
	members := make(map[string]*memberFilter, len(rows))
	var updated []string
	for _, r := range rows {
		rooms = append(rooms, r.RoomInfo)
		if r.MemberRev == nil {
			continue // 取得中に部屋が消えた
		}
		if m, ok := q.members[r.Id]; ok && m.rev == *r.MemberRev {
			members[r.Id] = m
		} else {
			updated = append(updated, r.Id)
		}
	}
	news, err := selectMemberFilters(ctx, q.db, updated)
	if err != nil {
		q.result = nil
		q.lastError = err
		return nil, nil, nil, err
	}
	maps.Copy(members, news)

	props := []binary.Dict{}
	for _, r := range rooms {
		um, err := unmarshalProps(r.PublicProps)
		if err != nil {
			log.Errorf("props unmarshal error: %+v", err)
			props = append(props, binary.Dict{})
			continue
		}
		props = append(props, um)
	}

	q.result = rooms
	q.members = members
	q.props = props
	q.lastError = nil
	q.lastUpdated = time.Now()

	return q.result, q.props, q.members, q.lastError
}

type RoomCache struct {
	sync.Mutex
	db      *sqlx.DB
	expire  time.Duration
	queries map[string]map[uint32]*roomCacheQuery
}

func NewRoomCache(db *sqlx.DB, expire time.Duration) *RoomCache {
	return &RoomCache{
		db:      db,
		expire:  expire,
		queries: make(map[string]map[uint32]*roomCacheQuery),
	}
}

func (c *RoomCache) GetRooms(ctx context.Context, appId string, searchGroup uint32) ([]*pb.RoomInfo, []binary.Dict, map[string]*memberFilter, error) {
	c.Lock()
	q := c.queries[appId][searchGroup]
	if q == nil {
		if c.queries[appId] == nil {
			c.queries[appId] = make(map[uint32]*roomCacheQuery)
		}
		q = newRoomCacheQuery(c.db, c.expire,
			"SELECT room.*, f.rev AS member_rev FROM room LEFT JOIN room_member_filter f ON f.room_id = room.id "+
				"WHERE room.app_id = ? AND room.search_group = ? AND room.visible = 1 LIMIT 1000",
			appId, searchGroup)
		c.queries[appId][searchGroup] = q
	}
	c.Unlock()

	return q.do(ctx)
}
