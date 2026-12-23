package hub

import (
	"testing"

	"wsnet2/client"
)

func TestIsBlocked(t *testing.T) {
	h := &Hub{room: &client.Room{Players: map[string]*client.Player{
		"p1": {Id: "p1", BlockedIds: []string{"bad"}},
		"p2": {Id: "p2"},
	}}}

	for _, test := range []struct {
		id      ClientID
		blocked []string
		want    bool
	}{
		{"watcher", nil, false},
		{"watcher", []string{"other"}, false},
		{"watcher", []string{"other", "p2"}, true}, // 観戦者が拒否
		{"bad", nil, true},                         // Playerが拒否
	} {
		if got := h.isBlocked(test.id, test.blocked); got != test.want {
			t.Errorf("isBlocked(%v, %v) = %v, wants %v", test.id, test.blocked, got, test.want)
		}
	}
}
