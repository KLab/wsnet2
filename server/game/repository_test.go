package game

import (
	"context"
	crand "crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/jmoiron/sqlx"
	"golang.org/x/xerrors"
	"google.golang.org/grpc/codes"

	"wsnet2/common"
	"wsnet2/config"
	"wsnet2/log"
	"wsnet2/pb"
)

func TestMain(m *testing.M) {
	defer log.InitLogger(&config.LogConf{LogStdoutLevel: uint32(log.NOLOG)})()
	m.Run()
}

func TestQueries(t *testing.T) {
	ok, err := regexp.MatchString(
		`INSERT INTO room \((.+,|)id(,.+|)\) VALUES \((.+,|):id(,.+|)\)`,
		roomInsertQuery)
	if err != nil {
		t.Fatalf("roomInsertQuery match error: %+v", err)
	}
	if !ok {
		t.Fatalf("roomInsertQuery not match: %v, %v", ok, roomInsertQuery)
	}

	ok, err = regexp.MatchString(
		`UPDATE room SET (.+,|)app_id=:app_id(,.+|) WHERE id=:id`,
		roomUpdateQuery)
	if err != nil {
		t.Fatalf("roomUpdateQuery match error: %+v", err)
	}
	if !ok {
		t.Fatalf("roomUpdateQuery not match: %v, %v", ok, roomUpdateQuery)
	}
}

func TestIsValidRoomId(t *testing.T) {
	tests := map[string]bool{
		"0123456789abcdef0123456789abcdef":  true,
		"0123456789ABCDEF0123456789ABCDEF":  false,
		"0123456789abcdef0123456789abcde":   false,
		"0123456789abcdef0123456789abcdef0": false,
		"":                                  false,
	}

	for id, valid := range tests {
		if IsValidRoomId(id) != valid {
			t.Errorf("IsValidRoomId(%v) wants %v", id, valid)
		}
	}
}

func newDbMock(t *testing.T) (*sqlx.DB, sqlmock.Sqlmock) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock error: %+v", err)
	}
	return sqlx.NewDb(db, "mysql"), mock
}

func newTestRepo(t *testing.T) (*Repository, sqlmock.Sqlmock) {
	db, mock := newDbMock(t)
	mock.MatchExpectationsInOrder(false) // PlayerLogが非同期に書き込まれるため
	return &Repository{
		hostId: 1,
		app:    &pb.App{Id: "testing"},
		conf: &config.GameConf{
			RetryCount: 1,
			MaxRooms:   10,
			MaxClients: 10,
			ClientConf: config.ClientConf{EventBufSize: 16, AuthKeyLen: 32},
		},
		db:      db,
		rooms:   make(map[RoomID]*Room),
		clients: make(map[ClientID]map[RoomID]*Client),
	}, mock
}

func TestNewRoomInfo(t *testing.T) {
	const lenId = common.RoomIdLen
	ctx := context.Background()
	db, mock := newDbMock(t)
	retryCount := 3
	maxNumber := 999

	repo := &Repository{
		app: &pb.App{Id: "testing"},
		conf: &config.GameConf{
			RetryCount: retryCount,
			MaxRoomNum: maxNumber,
		},
		db: db,
	}

	dupErr := xerrors.Errorf("Duplicate entry")

	op := &pb.RoomOption{
		Visible:        true,
		Watchable:      false,
		WithNumber:     true,
		SearchGroup:    5,
		ClientDeadline: 30,
		MaxPlayers:     10,
		PublicProps:    []byte{1, 2, 3, 4, 5, 6, 7, 8},
		PrivateProps:   []byte{11, 12, 13, 14, 15, 16, 17, 18},
	}

	// 生成されるはずの値
	var seed [16]byte
	_, _ = crand.Read(seed[:])
	s1 := binary.NativeEndian.Uint64(seed[:8])
	s2 := binary.NativeEndian.Uint64(seed[8:])
	randsrc = rand.New(rand.NewPCG(s1, s2))

	id1 := RandomHex(lenId)
	num1 := randsrc.Int32N(int32(maxNumber)) + 1
	id2 := RandomHex(lenId)
	num2 := randsrc.Int32N(int32(maxNumber)) + 1

	insQuery := "INSERT INTO room "
	mock.ExpectBegin()
	mock.ExpectExec(insQuery).WillReturnError(dupErr)
	mock.ExpectExec(insQuery).WillReturnResult(sqlmock.NewResult(1, 1))

	randsrc = rand.New(rand.NewPCG(s1, s2))
	tx, _ := db.Beginx()
	ri, err := repo.newRoomInfo(ctx, tx, op)
	if err != nil {
		t.Fatalf("NewRoomInfo fail: %v", err)
	}

	if ri.Id == id1 || ri.Id != id2 {
		t.Fatalf("ri.Id = %v, wants %v", ri.Id, id2)
	}
	if ri.Number.Number == num1 || ri.Number.Number != num2 {
		t.Fatalf("ri.Number = %v, wants %v", ri.Number.Number, num2)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}

	// リトライ回数オーバーでエラーになるはず
	for i := 0; i < retryCount; i++ {
		mock.ExpectExec(insQuery).WillReturnError(dupErr)
	}
	_, err = repo.newRoomInfo(ctx, tx, op)
	if !errors.Is(err, dupErr) {
		t.Fatalf("NewRoomInfo error: %v wants %v", err, dupErr)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestRandomHexRoomId(t *testing.T) {
	const lenId = common.RoomIdLen
	rid := RandomHex(lenId)

	if len(rid) != lenId {
		t.Errorf("room id len = %v wants %v (%q)", len(rid), lenId, rid)
	}

	ok, err := regexp.MatchString(common.RoomIdPattern, rid)
	if err != nil || !ok {
		t.Errorf("room id pattern missmatch: %v", rid)
	}
}

func TestCreateRoomInsertsMemberFilter(t *testing.T) {
	repo, mock := newTestRepo(t)
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO room ").WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec("INSERT INTO room_member_filter ").
		WithArgs(sqlmock.AnyArg(), 1, 0, `["master"]`, `["a","b"]`).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	op := &pb.RoomOption{MaxPlayers: 2, ClientDeadline: 60}
	_, err := repo.CreateRoom(context.Background(), op, &pb.ClientInfo{Id: "master"}, "", []string{"b", "a", "b"})
	if err != nil {
		t.Fatalf("CreateRoom: %+v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCreateRoomFailsWithoutMemberFilter(t *testing.T) {
	repo, mock := newTestRepo(t)
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO room ").WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec("INSERT INTO room_member_filter ").WillReturnError(fmt.Errorf("db error"))
	mock.ExpectRollback()

	_, err := repo.CreateRoom(context.Background(), &pb.RoomOption{}, &pb.ClientInfo{Id: "master"}, "", nil)
	if err == nil || err.Code() != codes.Internal {
		t.Fatalf("CreateRoom = %v, wants internal error", err)
	}
	if len(repo.rooms) != 0 {
		t.Fatalf("room must not be created")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
