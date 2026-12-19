package model

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestLeavesOrder(t *testing.T) {
	a, b, c := &TermSession{ID: "a"}, &TermSession{ID: "b"}, &TermSession{ID: "c"}
	root := &SplitNode{Vertical: true, Children: []*SplitNode{
		{Session: a},
		{Children: []*SplitNode{{Session: b}, {Session: c}}},
	}}
	var ids []string
	for _, l := range root.Leaves() {
		ids = append(ids, l.ID)
	}
	if strings.Join(ids, ",") != "a,b,c" {
		t.Fatalf("leaves = %v", ids)
	}
	var nilNode *SplitNode
	if nilNode.Leaves() != nil {
		t.Fatal("nil node has leaves")
	}
}

func TestUpgradeOldSchemaWithoutVersion(t *testing.T) {
	// A file written before schema_version existed.
	raw := []byte(`{"id":"20250101T000000.000Z","boot_id":"b0","created_at":"2025-01-01T00:00:00Z",
		"panes":{"u1":{"pane_uuid":"u1","claude":{"session_id":"s1","cwd":"/w","args":["claude"],"started_at":"2025-01-01T00:00:00Z"}}},
		"unknown_future_field":{"x":1}}`)
	s, err := DecodeSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	if s.SchemaVersion != SchemaVersion || s.ID != "20250101T000000.000Z" || s.Panes["u1"].Claude.SessionID != "s1" {
		t.Fatalf("decoded %+v", s)
	}
	up, err := Upgrade(raw)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	_ = json.Unmarshal(up, &doc)
	if doc["schema_version"].(float64) != SchemaVersion {
		t.Fatalf("schema_version not set: %v", doc["schema_version"])
	}
}

func TestUpgradeCurrentAndNewerUnchanged(t *testing.T) {
	for _, v := range []int{SchemaVersion, SchemaVersion + 5} {
		raw, _ := json.Marshal(map[string]any{"schema_version": v, "id": "x"})
		up, err := Upgrade(raw)
		if err != nil || string(up) != string(raw) {
			t.Fatalf("v%d: %s %v", v, up, err)
		}
	}
}

func TestUpgradeErrors(t *testing.T) {
	if _, err := Upgrade([]byte("{not json")); err == nil {
		t.Fatal("want parse error")
	}
	if _, err := Upgrade([]byte(`[1,2]`)); err == nil {
		t.Fatal("want error for non-object")
	}
	if _, err := Upgrade([]byte(`{"schema_version":-3}`)); err == nil {
		t.Fatal("want missing-migration error for negative version")
	}
	saved := migrations[0]
	migrations[0] = func(map[string]any) error { return errTest }
	defer func() { migrations[0] = saved }()
	if _, err := Upgrade([]byte(`{}`)); err == nil || !strings.Contains(err.Error(), "migrate schema 0") {
		t.Fatalf("want migration error, got %v", err)
	}
}

type testErr string

func (e testErr) Error() string { return string(e) }

const errTest = testErr("boom")

func TestDecodeSnapshotErrors(t *testing.T) {
	if _, err := DecodeSnapshot([]byte(`{"schema_version":1}`)); err == nil {
		t.Fatal("missing id must fail")
	}
	if _, err := DecodeSnapshot([]byte(`{"schema_version":1,"id":5}`)); err == nil {
		t.Fatal("wrong type must fail")
	}
	if _, err := DecodeSnapshot([]byte(`garbage`)); err == nil {
		t.Fatal("garbage must fail")
	}
}

func TestDecodePane(t *testing.T) {
	p, err := DecodePane([]byte(`{"pane_uuid":"u","activity":{"state":"working","updated_at":"2026-01-01T00:00:00Z"}}`))
	if err != nil || p.PaneUUID != "u" || p.Activity.State != StateWorking || p.SchemaVersion != SchemaVersion {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := DecodePane([]byte(`{"pane_uuid":7}`)); err == nil {
		t.Fatal("want type error")
	}
	if _, err := DecodePane([]byte(`nope`)); err == nil {
		t.Fatal("want parse error")
	}
}

func TestSnapshotRoundTrip(t *testing.T) {
	boot := "b1"
	s := Snapshot{SchemaVersion: SchemaVersion, ID: "id1", BootID: "b0", CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		RestoredInBoot: &boot, Mux: []MuxState{{Socket: "/tmp/s", Sessions: []MuxSession{{Name: "a", Windows: []MuxWindow{{Index: 3}}}}}}}
	b, _ := json.Marshal(s)
	got, err := DecodeSnapshot(b)
	if err != nil {
		t.Fatal(err)
	}
	if *got.RestoredInBoot != "b1" || got.Mux[0].Sessions[0].Windows[0].Index != 3 || !got.CreatedAt.Equal(s.CreatedAt) {
		t.Fatalf("%+v", got)
	}
}

func FuzzDecodeSnapshot(f *testing.F) {
	f.Add([]byte(`{"id":"a"}`))
	f.Add([]byte(`{"schema_version":1,"id":"a","panes":{"u":{"claude":{"session_id":"s"}}}}`))
	f.Add([]byte(`{"schema_version":0,"id":"a","mux":[{"socket":"/s","sessions":[{"name":"x","windows":[{"index":1,"panes":[{"id":"%1"}]}]}]}]}`))
	f.Add([]byte(`{"schema_version":99,"id":"z"}`))
	f.Add([]byte(`{"schema_version":"1","id":"a"}`))
	f.Add([]byte(`{"schema_version":1e308,"id":"a"}`))
	f.Add([]byte(`{"schema_version":-1e308,"id":"a"}`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		s, err := DecodeSnapshot(raw)
		if err == nil && (s == nil || s.ID == "") {
			t.Fatal("nil error but no snapshot id")
		}
		if up, err := Upgrade(raw); err == nil {
			// upgrading is idempotent
			up2, err := Upgrade(up)
			if err != nil {
				t.Fatalf("second upgrade failed: %v", err)
			}
			var a, b any
			if json.Unmarshal(up, &a) != nil || json.Unmarshal(up2, &b) != nil {
				t.Fatal("upgrade produced invalid JSON")
			}
		}
		_, _ = DecodePane(raw)
	})
}
