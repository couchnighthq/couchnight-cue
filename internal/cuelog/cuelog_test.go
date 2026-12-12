package cuelog

import (
	"bytes"
	"encoding/json"
	"testing"
)

// Each line is one JSON object with hclog's keys, so go-plugin can read the
// level and fields of what Cue writes to stderr.
func TestLinesUseHclogKeys(t *testing.T) {
	var buf bytes.Buffer
	New(&buf).Warn("ask falls back", "ask_id", "a1", "reason", "pick_failed")
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatalf("line %q: %v", buf.String(), err)
	}
	for k, want := range map[string]string{"@level": "warn", "@message": "ask falls back", "@module": Module, "ask_id": "a1", "reason": "pick_failed"} {
		if line[k] != want {
			t.Errorf("%s = %v, want %q", k, line[k], want)
		}
	}
	if _, ok := line["@timestamp"]; !ok {
		t.Error("no @timestamp")
	}
	Or(nil).Error("dropped")
}
