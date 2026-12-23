package common

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

type testID string

func TestStringList(t *testing.T) {
	tests := map[string]struct {
		list StringList[testID]
		json string
	}{
		"nil":    {nil, `[]`},
		"empty":  {StringList[testID]{}, `[]`},
		"values": {StringList[testID]{"user1", `quo"te`, "日本語"}, `["user1","quo\"te","日本語"]`},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			v, err := tc.list.Value()
			if err != nil {
				t.Fatalf("Value: %+v", err)
			}
			if v != tc.json {
				t.Fatalf("Value = %#v, wants %#v", v, tc.json)
			}

			for _, src := range []any{v, []byte(v.(string))} {
				got := StringList[testID]{"old"}
				if err := got.Scan(src); err != nil {
					t.Fatalf("Scan(%T): %+v", src, err)
				}
				if diff := cmp.Diff(append([]testID{}, tc.list...), append([]testID{}, got...)); diff != "" {
					t.Fatalf("Scan(%T) (-want +got):\n%s", src, diff)
				}
			}
		})
	}

	got := StringList[testID]{"old"}
	if err := got.Scan(nil); err != nil || got != nil {
		t.Fatalf("Scan(nil) = %v, %v", got, err)
	}
	if err := got.Scan(1); err == nil {
		t.Fatalf("Scan(int) must be error")
	}
	if err := got.Scan("broken"); err == nil {
		t.Fatalf("Scan(broken json) must be error")
	}
}
