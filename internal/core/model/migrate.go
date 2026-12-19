package model

import (
	"encoding/json"
	"fmt"
)

// migrations[v] upgrades a generic JSON document from version v to v+1.
// A restore never fails because of an old schema: unknown fields are ignored and
// missing ones take zero values.
var migrations = map[int]func(map[string]any) error{
	// 0 → 1: files written before versioning had no schema_version field.
	0: func(map[string]any) error { return nil },
}

// Upgrade brings a raw JSON document to SchemaVersion and returns the upgraded bytes.
// Documents from a newer schema are returned unchanged (best-effort forward compatibility).
func Upgrade(raw []byte) ([]byte, error) {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse document: %w", err)
	}
	if doc == nil {
		return nil, fmt.Errorf("parse document: not a JSON object")
	}
	v := 0
	if f, ok := doc["schema_version"].(float64); ok {
		v = int(f)
	}
	if v >= SchemaVersion {
		return raw, nil
	}
	for ; v < SchemaVersion; v++ {
		m, ok := migrations[v]
		if !ok {
			return nil, fmt.Errorf("no migration from schema %d", v)
		}
		if err := m(doc); err != nil {
			return nil, fmt.Errorf("migrate schema %d: %w", v, err)
		}
	}
	doc["schema_version"] = SchemaVersion
	return json.Marshal(doc)
}

// DecodeSnapshot parses and upgrades a snapshot file.
func DecodeSnapshot(raw []byte) (*Snapshot, error) {
	up, err := Upgrade(raw)
	if err != nil {
		return nil, err
	}
	var s Snapshot
	if err := json.Unmarshal(up, &s); err != nil {
		return nil, fmt.Errorf("decode snapshot: %w", err)
	}
	if s.ID == "" {
		return nil, fmt.Errorf("decode snapshot: missing id")
	}
	return &s, nil
}

// DecodePane parses and upgrades a pane file.
func DecodePane(raw []byte) (*PaneRecord, error) {
	up, err := Upgrade(raw)
	if err != nil {
		return nil, err
	}
	var p PaneRecord
	if err := json.Unmarshal(up, &p); err != nil {
		return nil, fmt.Errorf("decode pane: %w", err)
	}
	return &p, nil
}
