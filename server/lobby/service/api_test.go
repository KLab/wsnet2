package service

import (
	"testing"

	"wsnet2/pb"
)

func TestValidateClientId(t *testing.T) {
	tests := map[string]struct {
		userId string
		info   *pb.ClientInfo
		ok     bool
	}{
		"match":          {"user1", &pb.ClientInfo{Id: "user1"}, true},
		"mismatch":       {"user1", &pb.ClientInfo{Id: "user2"}, false},
		"case mismatch":  {"user1", &pb.ClientInfo{Id: "User1"}, false},
		"empty":          {"user1", &pb.ClientInfo{}, false},
		"no client info": {"user1", nil, false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			err := validateClientId(header{userId: tc.userId}, tc.info)
			if (err == nil) != tc.ok {
				t.Fatalf("validateClientId = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}
