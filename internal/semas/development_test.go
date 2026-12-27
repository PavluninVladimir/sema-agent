package semas

import "testing"

func TestDevelopmentRoute(t *testing.T) {
	both := DevelopmentRoute{"space-A", "remote", true}
	local := DevelopmentRoute{"space-A", "remote", false}
	for _, tc := range []struct {
		name         string
		route        DevelopmentRoute
		assigned     string
		desk, server bool
		want         string
		action       DeliveryAction
	}{
		{"prefer desk", both, "", true, true, "space-A", ProcessEvent},
		{"desk alone", both, "", true, false, "space-A", ProcessEvent},
		{"server alone", both, "", false, true, "remote", ProcessEvent},
		{"both offline", both, "", false, false, "", WaitForPeer},
		{"local only", local, "", false, true, "", WaitForPeer},
		{"lost reply", both, "space-A", false, true, "space-A", WaitForPeer},
		{"desk reconnected", both, "space-A", true, true, "space-A", ReconcileEvent},
		{"server lost reply", both, "remote", true, false, "remote", WaitForPeer},
		{"desk returned", both, "remote", true, true, "remote", ReconcileEvent},
		{"server revoked", local, "remote", true, true, "", BlockDelivery},
		{"space replaced", both, "space-B", true, true, "", BlockDelivery},
		{"revoked", DevelopmentRoute{}, "", true, true, "", BlockDelivery},
		{"ambiguous", DevelopmentRoute{"A", "A", true}, "", true, true, "", BlockDelivery},
		{"missing server", DevelopmentRoute{"A", "", true}, "", false, true, "", BlockDelivery},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, action := tc.route.Decide(tc.assigned, tc.desk, tc.server)
			if got != tc.want || action != tc.action {
				t.Fatalf("got (%q, %d), want (%q, %d)", got, action, tc.want, tc.action)
			}
		})
	}
}
