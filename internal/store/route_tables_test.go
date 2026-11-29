package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/voidstarit/rookery/internal/store"
)

// TestDeleteRouteTablesByNetworkRemovesRoutes guards the cleanup contract for
// network-owned VRF tables: deleting the table records must also remove the
// routes stored in them, because routes has no foreign key to route_tables.
// Orphan routes otherwise make infrastructure reconciliation fail forever.
func TestDeleteRouteTablesByNetworkRemovesRoutes(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	network, err := st.CreateNetwork(ctx, store.Network{
		Name: "route-delete", BridgeDomainID: 903,
		IPv4CIDR: "10.30.0.0/24", IPv6CIDR: "fd00:30::/64",
	})
	if err != nil {
		t.Fatal(err)
	}
	const networkTableID = 150003
	for _, ipv6 := range []bool{false, true} {
		if _, err := st.CreateRouteTable(ctx, store.RouteTable{
			Name: "network-route-delete", TableID: networkTableID,
			IPv6: ipv6, NetworkID: network.ID,
		}); err != nil {
			t.Fatalf("create network route table (ipv6=%v): %v", ipv6, err)
		}
	}
	route, err := st.CreateRoute(ctx, store.Route{
		TableID: networkTableID, Prefix: "10.30.1.0/24", NextHop: "10.30.0.1",
	})
	if err != nil {
		t.Fatal(err)
	}

	const keptTableID = 160003
	if _, err := st.CreateRouteTable(ctx, store.RouteTable{Name: "keep", TableID: keptTableID}); err != nil {
		t.Fatal(err)
	}
	keptRoute, err := st.CreateRoute(ctx, store.Route{
		TableID: keptTableID, Prefix: "10.40.1.0/24", NextHop: "10.40.0.1",
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := st.DeleteRouteTablesByNetwork(ctx, network.ID); err != nil {
		t.Fatalf("delete network route tables: %v", err)
	}
	if _, err := st.GetRoute(ctx, route.ID); !errors.Is(err, store.ErrRouteNotFound) {
		t.Fatalf("orphan route still present: %v", err)
	}
	if _, err := st.GetRouteTableByID(ctx, networkTableID, false); !errors.Is(err, store.ErrRouteTableNotFound) {
		t.Fatalf("network route table still present: %v", err)
	}
	if _, err := st.GetRoute(ctx, keptRoute.ID); err != nil {
		t.Fatalf("unrelated route was removed: %v", err)
	}
	if _, err := st.GetRouteTableByID(ctx, keptTableID, false); err != nil {
		t.Fatalf("unrelated route table was removed: %v", err)
	}
}

// TestDeleteRouteTablesByNetworkClosedStore exercises the transaction startup
// failure path: a closed store cannot begin the cleanup transaction.
func TestDeleteRouteTablesByNetworkClosedStore(t *testing.T) {
	st := newTestStore(t)
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	if err := st.DeleteRouteTablesByNetwork(context.Background(), 1); err == nil {
		t.Fatal("expected an error from a closed store")
	}
}
