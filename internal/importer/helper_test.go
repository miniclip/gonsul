package importer

import (
	"encoding/base64"
	"testing"

	"github.com/miniclip/gonsul/internal/config"
)

type fakeConfig struct {
	config.IConfig
	allowDeletes string
}

func (f fakeConfig) DoSecrets() bool      { return false }
func (f fakeConfig) AllowDeletes() string { return f.allowDeletes }

func TestCreateOperationMatrixEmptiedFile(t *testing.T) {
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	live := map[string]string{"kept": b64("v"), "emptied": b64("old"), "removed": b64("old")}
	local := map[string]string{"kept": "v", "emptied": ""}

	for allow, wantDeletes := range map[string]int{"true": 2, "false": 2, "skip": 0} {
		imp := &importer{config: fakeConfig{allowDeletes: allow}}
		ops := imp.createOperationMatrix(live, local)
		if ops.GetTotalDeletes() != wantDeletes || ops.GetTotalInserts() != 0 || ops.GetTotalUpdates() != 0 {
			t.Errorf("allow-deletes=%s: got %d deletes, %d inserts, %d updates; want %d deletes only",
				allow, ops.GetTotalDeletes(), ops.GetTotalInserts(), ops.GetTotalUpdates(), wantDeletes)
		}
	}
}
