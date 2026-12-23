package game

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestNewClientIdSet(t *testing.T) {
	got := newClientIdSet([]string{"b", "", "a", "b"}).list()
	if diff := cmp.Diff([]ClientID{"a", "b"}, got); diff != "" {
		t.Fatalf("(-want +got):\n%s", diff)
	}
	if got := newClientIdSet(nil).list(); len(got) != 0 {
		t.Fatalf("list = %#v, wants empty", got)
	}
}
