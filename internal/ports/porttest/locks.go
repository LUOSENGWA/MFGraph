package porttest

import (
	"github.com/LUOSENGWA/MFGraph/internal/ports"
	"testing"
)

func testFences(t *testing.T, s Store) {
	var l ports.Lease
	tx(t, s, func(tx ports.Tx) error {
		f, err := s.Fence(ctx, tx, wsA, 1000)
		if err != nil {
			return err
		}
		if f.Token != 0 || f.Now <= 0 {
			t.Fatal(f)
		}
		if err = s.BumpFence(ctx, tx, wsA, f); err != nil {
			return err
		}
		l = ports.Lease{ID: brA, WorkspaceID: wsA, Owner: "me", OwnerType: "worker", Prefix: "a/图", Token: 1, Mode: "exclusive", Instance: "app", TTL: 1, Status: "active", Acquired: f.Now - 2000000, Heartbeat: f.Now - 2000000, Expires: f.Now - 1000000}
		return s.SaveLease(ctx, tx, l, true)
	})
	ids, err := s.ExpiredWorkspaces(ctx, 1000, 99)
	if err != nil || len(ids) != 1 || ids[0] != wsA {
		t.Fatal(ids, err)
	}
	tx(t, s, func(tx ports.Tx) error {
		f, err := s.Fence(ctx, tx, wsA, 2000)
		if err != nil {
			return err
		}
		if f.Token != 1 {
			t.Fatal(f)
		}
		active, err := s.ActiveLeases(ctx, tx, wsA)
		if err != nil || len(active) != 1 || active[0] != l {
			t.Fatal(active, err)
		}
		l.Status, l.Released = "expired", f.Now
		if err := s.SaveLease(ctx, tx, l, false); err != nil {
			return err
		}
		v, err := s.GetLease(ctx, tx, brA)
		if err != nil || v != l {
			t.Fatal(v, err)
		}
		return nil
	})
}
