package lobby

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/jmoiron/sqlx"

	"wsnet2/binary"
	"wsnet2/pb"
)

func TestFilterBlocked(t *testing.T) {
	rooms := []*pb.RoomInfo{{Id: "room1"}, {Id: "room2"}, {Id: "room3"}}
	props := make([]binary.Dict, len(rooms))
	members := map[string]*memberFilter{
		"room1": {players: []string{"p1", "p2"}, blocked: toSet([]string{"bad"})},
		"room2": {players: []string{"p3"}, blocked: toSet(nil)},
		// room3はDBから取得できなかった
	}

	for name, tc := range map[string]struct {
		userId  string
		blocked []string
		limit   int
		want    []string
	}{
		"no relation":          {"user", []string{"other"}, 0, []string{"room1", "room2", "room3"}},
		"no list":              {"user", nil, 0, []string{"room1", "room2", "room3"}},
		"blocked by player":    {"bad", nil, 0, []string{"room2", "room3"}},
		"user blocks player":   {"user", []string{"p2"}, 0, []string{"room2", "room3"}},
		"both":                 {"bad", []string{"p3"}, 0, []string{"room3"}},
		"already in the room":  {"p1", []string{"p2", "p3"}, 0, []string{"room1", "room3"}},
		"limit counts matched": {"bad", nil, 1, []string{"room2"}},
	} {
		t.Run(name, func(t *testing.T) {
			blocks := newBlockFilter(members, tc.userId, tc.blocked)
			got := roomIds(filter(rooms, props, nil, blocks, tc.limit, false, false, logger))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("rooms = %v, wants %v", got, tc.want)
			}
		})
	}
	if got := filter(rooms, props, nil, nil, 0, false, false, logger); len(got) != 3 {
		t.Fatalf("nil blockFilter must not filter: %v", roomIds(got))
	}
}

func roomIds(rooms []*pb.RoomInfo) []string {
	ids := make([]string, len(rooms))
	for i, r := range rooms {
		ids[i] = r.Id
	}
	return ids
}

// TestRoomCacheMembers : revが変わった部屋のmemberFilterだけをDBから取得する
func TestRoomCacheMembers(t *testing.T) {
	mdb, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	cache := NewRoomCache(sqlx.NewDb(mdb, "mysql"), 0)

	for i, tc := range []struct {
		revs  map[string]any
		fetch []string // memberFilterを取得する部屋
	}{
		{map[string]any{"r1": 0, "r2": 3}, []string{"r1", "r2"}},
		{map[string]any{"r1": 0, "r2": 3}, nil},
		{map[string]any{"r1": 0, "r2": 4, "r3": 0}, []string{"r2", "r3"}},
		{map[string]any{"r1": 0, "r2": nil, "r3": 0}, nil}, // r2が取得中に消えた
		{map[string]any{"r3": 0}, nil},
	} {
		ids := make([]string, 0, len(tc.revs))
		for id := range tc.revs {
			ids = append(ids, id)
		}
		slices.Sort(ids)

		rows := sqlmock.NewRows([]string{"id", "member_rev"})
		for _, id := range ids {
			rows.AddRow(id, tc.revs[id])
		}
		mock.ExpectQuery("SELECT room").WillReturnRows(rows)
		if tc.fetch != nil {
			rows := sqlmock.NewRows([]string{"room_id", "rev", "players", "blocked"})
			q := mock.ExpectQuery("SELECT room_id, rev, players, blocked FROM room_member_filter")
			for _, id := range tc.fetch {
				rows.AddRow(id, tc.revs[id], `["p"]`, fmt.Sprintf(`["%s-%v"]`, id, tc.revs[id]))
			}
			if len(tc.fetch) == 2 {
				q.WithArgs(tc.fetch[0], tc.fetch[1])
			}
			q.WillReturnRows(rows)
		}

		_, _, members, err := cache.GetRooms(context.Background(), "app", 1)
		if err != nil {
			t.Fatalf("[%v] GetRooms: %+v", i, err)
		}
		want := 0
		for id, rev := range tc.revs {
			if rev == nil {
				continue
			}
			want++
			if m := members[id]; m == nil {
				t.Errorf("[%v] %v: no memberFilter", i, id)
			} else if _, ok := m.blocked[fmt.Sprintf("%s-%v", id, rev)]; !ok {
				t.Errorf("[%v] %v: blocked = %v, wants rev %v", i, id, m.blocked, rev)
			}
		}
		if len(members) != want {
			t.Errorf("[%v] members = %v, wants %v rooms", i, members, want)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("[%v] %v", i, err)
		}
	}
}

func TestSearchBlocked(t *testing.T) {
	if lobbyDB == nil {
		t.Skip("require database")
	}
	lobbyDB.MustExec("DROP TABLE IF EXISTS `room`, `room_member_filter`")
	lobbyDB.MustExec(
		"CREATE TABLE room (\n" +
			"  `id`     VARCHAR(32) PRIMARY KEY,\n" +
			"  `app_id` VARCHAR(32) NOT NULL,\n" +
			"  `host_id` INTEGER UNSIGNED NOT NULL,\n" +
			"  `visible` TINYINT NOT NULL,\n" +
			"  `joinable` TINYINT NOT NULL,\n" +
			"  `watchable` TINYINT NOT NULL,\n" +
			"  `number` INTEGER,\n" +
			"  `search_group` INTEGER UNSIGNED NOT NULL,\n" +
			"  `max_players` INTEGER UNSIGNED NOT NULL,\n" +
			"  `players` INTEGER UNSIGNED NOT NULL,\n" +
			"  `watchers` INTEGER UNSIGNED NOT NULL,\n" +
			"  `props` BLOB,\n" +
			"  `created` DATETIME\n" +
			") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4")
	lobbyDB.MustExec(
		"CREATE TABLE `room_member_filter` (\n" +
			"  `room_id` VARCHAR(32) PRIMARY KEY,\n" +
			"  `host_id` INTEGER UNSIGNED NOT NULL,\n" +
			"  `rev`     INTEGER UNSIGNED NOT NULL,\n" +
			"  `players` JSON NOT NULL,\n" +
			"  `blocked` JSON NOT NULL\n" +
			") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4")
	lobbyDB.MustExec(`INSERT INTO room VALUES
		("r1", "app", 1, 1, 1, 1, 11, 5, 4, 1, 0, "", NULL),
		("r2", "app", 1, 1, 1, 1, 12, 5, 4, 1, 0, "", NULL)`)
	lobbyDB.MustExec(`INSERT INTO room_member_filter VALUES
		("r1", 1, 0, '["p1"]', '["悪い\\"人"]'),
		("r2", 1, 0, '["p2"]', '[]')`)

	ctx := context.Background()
	rs := &RoomService{db: lobbyDB, roomCache: NewRoomCache(lobbyDB, time.Nanosecond)}
	check := func(userId string, blocked []string, want ...string) {
		t.Helper()
		for name, search := range map[string]func() ([]*pb.RoomInfo, error){
			"Search": func() ([]*pb.RoomInfo, error) {
				return rs.Search(ctx, "app", userId, 5, nil, blocked, 0, true, false, logger)
			},
			"SearchByIds": func() ([]*pb.RoomInfo, error) {
				return rs.SearchByIds(ctx, "app", userId, []string{"r1", "r2"}, nil, blocked, logger)
			},
			"SearchByNumbers": func() ([]*pb.RoomInfo, error) {
				return rs.SearchByNumbers(ctx, "app", userId, []int32{11, 12}, nil, blocked, logger)
			},
		} {
			rooms, err := search()
			if err != nil {
				t.Fatalf("%v: %+v", name, err)
			}
			got := roomIds(rooms)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("%v(%v, %v) = %v, wants %v", name, userId, blocked, got, want)
			}
		}
	}

	check("user", nil, "r1", "r2")
	check(`悪い"人`, nil, "r2")
	check("user", []string{"p2"}, "r1")
	check("p1", []string{"p1"}, "r1", "r2")

	lobbyDB.MustExec(`UPDATE room_member_filter SET rev = 1, players = '["p1","p3"]', blocked = '["user"]' WHERE room_id = "r1"`)
	check("user", nil, "r2")
	check(`悪い"人`, nil, "r1", "r2")
	check("other", []string{"p3"}, "r2")

	lobbyDB.MustExec(`DELETE FROM room WHERE id = "r1"`)
	check("other", nil, "r2")
}
