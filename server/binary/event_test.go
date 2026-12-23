package binary

import (
	"bytes"
	"fmt"
	"slices"
	"testing"

	"wsnet2/pb"
)

func TestBlockedIds(t *testing.T) {
	cli := &pb.ClientInfo{Id: "user", Props: MarshalDict(Dict{"key": MarshalInt(1)})}
	many := make([]string, 1000) // Listの上限(255)を超えられること
	for i := range many {
		many[i] = fmt.Sprintf("user-%d", i)
	}

	for _, orig := range []*RegularEvent{NewEvJoined(cli), NewEvRejoined(cli)} {
		for _, want := range [][]string{nil, {"a"}, many} {
			got, blocked, err := SplitBlockedIds(AppendBlockedIds(orig, want))
			if err != nil {
				t.Fatalf("%v: %+v", orig.Type(), err)
			}
			if !slices.Equal(blocked, want) {
				t.Fatalf("%v: blocked = %v, wants %v", orig.Type(), blocked, want)
			}
			if got.Type() != orig.Type() || !bytes.Equal(got.Payload(), orig.Payload()) {
				t.Fatalf("event = %v, wants %v", got, orig)
			}
		}

		got, blocked, err := SplitBlockedIds(orig)
		if err != nil || blocked != nil || !bytes.Equal(got.Payload(), orig.Payload()) {
			t.Fatalf("%v without blocked: %v, %v, %v", orig.Type(), got, blocked, err)
		}

		broken := AppendBlockedIds(orig, []string{"a"})
		broken.payload = broken.payload[:len(broken.payload)-1]
		if _, _, err := SplitBlockedIds(broken); err == nil {
			t.Fatalf("%v: broken payload must be an error", orig.Type())
		}
	}
}

func TestIsRegularEvent(t *testing.T) {
	regular := NewRegularEvent(EvTypeMessage, nil)
	if ev, ok := IsRegularEvent(regular); !ok || ev != regular {
		t.Errorf("regular event: %v, %v", ev, ok)
	}
	for _, ev := range []Event{NewEvPeerReady(1), NewRegularEvent(EvTypeSucceeded, nil)} {
		if got, ok := IsRegularEvent(ev); ok || got != nil {
			t.Errorf("%v: %v, %v", ev.Type(), got, ok)
		}
	}
}
