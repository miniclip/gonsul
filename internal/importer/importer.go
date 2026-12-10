package importer

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/miniclip/gonsul/internal/config"
	"github.com/miniclip/gonsul/internal/util"
	"github.com/olekukonko/tablewriter"
)

const (
	opInsert = "INSERT"
	opUpdate = "UPDATE"
	opDelete = "DELETE"
)

// Consul caps a transaction at 64 operations and 512KB.
const (
	maxTxnOps   = 64
	maxTxnBytes = 500000
)

type Importer struct {
	cfg     config.Config
	log     *util.Logger
	consul  consul
	writing sync.Locker
}

// New returns an Importer that holds writing while it writes to Consul,
// so whoever takes writing never interrupts a sync halfway.
func New(cfg config.Config, log *util.Logger, writing sync.Locker) *Importer {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = cfg.TLS
	return &Importer{
		cfg: cfg,
		log: log,
		consul: consul{
			url:    strings.TrimSuffix(cfg.ConsulURL, "/"),
			acl:    cfg.ConsulACL,
			client: &http.Client{Transport: transport, Timeout: time.Duration(cfg.Timeout) * time.Second},
		},
		writing: writing,
	}
}

// Sync makes Consul's KV under the base path match desired.
func (im *Importer) Sync(desired map[string]string) error {
	live, err := im.consul.list(im.cfg.ConsulBasePath)
	if err != nil {
		return err
	}

	ops := plan(live, desired, im.cfg.AllowDeletes != "skip")
	txns := batches(ops)
	fmt.Println()
	if len(ops) == 0 {
		im.log.PrintInfo("No operations to process, all synced")
	} else {
		printTable(txns)
	}

	if im.cfg.DryRun() {
		return nil
	}
	if deletes := keys(ops, opDelete); len(deletes) > 0 && im.cfg.AllowDeletes == "false" {
		return &util.Error{Code: util.ErrorDeleteNotAllowed, Err: &util.DeletesRefused{Paths: deletes}}
	}

	im.writing.Lock()
	defer im.writing.Unlock()
	for i, txn := range txns {
		batch := strconv.Itoa(i + 1)
		if err := im.consul.txn(txn, batch); err != nil {
			return err
		}
		for _, o := range txn {
			im.log.PrintInfo("Operation: " + o.verb() + " Path: " + o.key + " Batch: " + batch)
		}
	}

	im.log.PrintInfo(fmt.Sprintf("Finished: %d Inserts, %d Updates %d Deletes",
		len(keys(ops, opInsert)), len(keys(ops, opUpdate)), len(keys(ops, opDelete))))
	return nil
}

type op struct {
	kind  string
	key   string
	value string // base64, as Consul stores it; empty for deletes
}

func (o op) verb() string {
	if o.kind == opDelete {
		return "delete"
	}
	return "set"
}

// plan lists the writes that turn live into desired, deletes last.
// An empty desired value is no key at all: an emptied file deletes its key.
func plan(live, desired map[string]string, deletes bool) []op {
	var ops []op
	for _, key := range slices.Sorted(maps.Keys(desired)) {
		if desired[key] == "" {
			continue
		}
		value := base64.StdEncoding.EncodeToString([]byte(desired[key]))
		switch liveValue, ok := live[key]; {
		case !ok:
			ops = append(ops, op{opInsert, key, value})
		case liveValue != value:
			ops = append(ops, op{opUpdate, key, value})
		}
	}
	if deletes {
		for _, key := range slices.Sorted(maps.Keys(live)) {
			if desired[key] == "" {
				ops = append(ops, op{kind: opDelete, key: key})
			}
		}
	}
	return ops
}

func keys(ops []op, kind string) []string {
	var keys []string
	for _, o := range ops {
		if o.kind == kind {
			keys = append(keys, o.key)
		}
	}
	return keys
}

func batches(ops []op) [][]op {
	var txns [][]op
	var txn []op
	size := len("[]")
	for _, o := range ops {
		n := len(o.json())
		if len(txn) > 0 && (len(txn) == maxTxnOps || size+len(",")+n > maxTxnBytes) {
			txns, txn, size = append(txns, txn), nil, len("[]")
		}
		if len(txn) > 0 {
			size += len(",")
		}
		txn, size = append(txn, o), size+n
	}
	if len(txn) > 0 {
		txns = append(txns, txn)
	}
	return txns
}

func printTable(txns [][]op) {
	table := tablewriter.NewWriter(os.Stdout)
	table.SetHeader([]string{"", "BATCH", "OP INDEX", "OPERATION NAME", "CONSUL VERB", "PATH"})
	table.SetAlignment(tablewriter.ALIGN_LEFT)
	for b, txn := range txns {
		for i, o := range txn {
			warning := ""
			if o.kind == opDelete {
				warning = "!!"
			}
			table.Append([]string{warning, strconv.Itoa(b + 1), strconv.Itoa(i), o.kind, o.verb(), o.key})
		}
	}
	table.Render()
}

// json is the op as a Consul transaction operation.
func (o op) json() []byte {
	var kv struct {
		KV struct {
			Verb  string
			Key   string
			Value string `json:",omitempty"`
		}
	}
	kv.KV.Verb, kv.KV.Key, kv.KV.Value = o.verb(), o.key, o.value
	b, _ := json.Marshal(kv) // only strings: cannot fail
	return b
}
