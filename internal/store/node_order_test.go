package store

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestAccountOrdersAcceptExistingNodeIDs(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	const generated = "agt_0123456789abcdef"
	const demo = "agt_demo_dual_stack"
	const hidden = "agt_demo_hidden"
	_, err := db.pool.Exec(ctx, `
		INSERT INTO agents(id,name,os,arch,capabilities,public_key,last_seen,enrolled_at,owner_id,admin_hidden)
		SELECT id,id,'linux','amd64','[]',decode(repeat(md5(id),2),'hex'),now(),now(),'fixture_owner',id=$2
		FROM unnest($1::text[]) AS fixture(id)`, []string{generated, demo, hidden}, hidden)
	if err != nil {
		t.Fatal(err)
	}
	viewer := WithConfigScope(ctx, "", true)
	for _, test := range []struct {
		name    string
		read    func(context.Context) (NodeOrder, error)
		save    func(context.Context, []string, int64, bool) (NodeOrder, error)
		ids     []string
		outside string
	}{
		{"nodes", db.ReadNodeOrder, db.SaveNodeOrder, []string{demo, generated}, hidden},
		{"traffic", db.ReadTrafficOrder, db.SaveTrafficOrder, []string{demo + ":443", generated + ":8443"}, hidden + ":443"},
	} {
		t.Run(test.name, func(t *testing.T) {
			saved, err := test.save(viewer, test.ids, 0, false)
			if err != nil || saved.Revision != 1 || !slices.Equal(saved.IDs, test.ids) {
				t.Fatalf("save existing node IDs: %+v, %v", saved, err)
			}
			if _, err := test.save(viewer, []string{test.ids[0], test.ids[0]}, 1, false); !errors.Is(err, ErrInvalid) {
				t.Fatalf("duplicate ID: %v", err)
			}
			if _, err := test.save(viewer, []string{test.outside}, 1, false); !errors.Is(err, ErrNotFound) {
				t.Fatalf("hidden node ID: %v", err)
			}
			if got, err := test.read(viewer); err != nil || got.Revision != saved.Revision || !slices.Equal(got.IDs, saved.IDs) {
				t.Fatalf("read saved order after rejected updates: %+v, %v", got, err)
			}
		})
	}
}
