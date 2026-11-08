package postgres

import (
	"math"
	"testing"
)

func TestStandUpstreamBudgetIncludesLedgerAndReserve(t *testing.T) {
	capBytes := int64(6 * (1 << 30))
	for _, tc := range []struct {
		name                  string
		payload, ack, reserve int64
		want                  bool
	}{
		{"payload alone fits but combined exceeds", capBytes - 100, 101, 0, false},
		{"exact aggregate boundary", capBytes - 100, 100, 0, true},
		{"reserve crosses boundary", capBytes - 100, 99, 2, false},
		{"negative invalid", -1, 0, 0, false},
		{"overflow invalid", math.MaxInt64, 1, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := standUpstreamBudgetFits(tc.payload, tc.ack, tc.reserve); got != tc.want {
				t.Fatal(got, tc.want)
			}
		})
	}
}
