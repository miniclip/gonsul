package importer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"

	"github.com/miniclip/gonsul/internal/util"
)

type consul struct {
	url    string // no trailing slash
	acl    string
	client *http.Client
}

// list returns every key under prefix with its base64 value.
func (c consul) list(prefix string) (map[string]string, error) {
	resp, body, err := c.do(http.MethodGet, "/"+path.Join("v1/kv", prefix)+"/?recurse=true", nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return map[string]string{}, nil
	}
	if resp.StatusCode >= 400 {
		return nil, util.Errorf(util.ErrorFailedConsulConnection, "Invalid response from consul: %s", resp.Status)
	}

	var entries []struct{ Key, Value string }
	if err := json.Unmarshal(body, &entries); err != nil {
		return nil, util.Errorf(util.ErrorFailedJsonDecode, "Unmarshal: %w", err)
	}
	live := make(map[string]string, len(entries))
	for _, e := range entries {
		live[e.Key] = e.Value
	}
	return live, nil
}

func (c consul) txn(ops []op, batch string) error {
	payload := []byte("[")
	for i, o := range ops {
		if i > 0 {
			payload = append(payload, ',')
		}
		payload = append(payload, o.json()...)
	}
	payload = append(payload, ']')

	resp, body, err := c.do(http.MethodPut, "/v1/txn", payload)
	if err != nil {
		return fmt.Errorf("%w in Batch %s", err, batch)
	}
	if resp.StatusCode != http.StatusOK {
		return util.Errorf(util.ErrorFailedConsulTxn, "TransactionError: %s in Batch %s", body, batch)
	}
	return nil
}

func (c consul) do(method, path string, payload []byte) (*http.Response, []byte, error) {
	req, err := http.NewRequest(method, c.url+path, bytes.NewReader(payload))
	if err != nil {
		return nil, nil, util.Errorf(util.ErrorFailedConsulConnection, "%s %s: %w", method, path, err)
	}
	if c.acl != "" {
		req.Header.Set("X-Consul-Token", c.acl)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, nil, util.Errorf(util.ErrorFailedConsulConnection, "%s: %w", method, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, util.Errorf(util.ErrorFailedReadingResponse, "%s %s: reading response: %w", method, path, err)
	}
	return resp, body, nil
}
