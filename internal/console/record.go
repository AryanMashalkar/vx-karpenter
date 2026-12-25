package console

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Format names a recording: a line of JSON for the header, then one for each thing the stream said.
const Format = "vx-console-recording"

type Header struct {
	Format     string `json:"format"`
	Version    int    `json:"version"`
	Sample     bool   `json:"sample"` // made up, not measured
	RecordedAt string `json:"recordedAt,omitempty"`
}

type Entry struct {
	At    int64           `json:"at"` // milliseconds since the recording began
	Event string          `json:"event"`
	Data  json.RawMessage `json:"data"`
}

// Record writes what the console at url streams to out, until ctx ends.
func Record(ctx context.Context, url, token string, out io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(url, "/")+"/api/stream", nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-VX-Token", token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		why, _ := io.ReadAll(io.LimitReader(res.Body, 1000))
		return fmt.Errorf("the console answered %s: %s", res.Status, why)
	}
	started := time.Now()
	lines := json.NewEncoder(out)
	if err := lines.Encode(Header{Format: Format, Version: 1, RecordedAt: started.UTC().Format(time.RFC3339)}); err != nil {
		return err
	}
	scanner := bufio.NewScanner(res.Body)
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	event := ""
	for scanner.Scan() {
		if e, ok := strings.CutPrefix(scanner.Text(), "event: "); ok {
			event = e
		}
		if d, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
			if err := lines.Encode(Entry{time.Since(started).Milliseconds(), event, json.RawMessage(d)}); err != nil {
				return err
			}
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	return errors.Join(errors.New("the stream ended"), scanner.Err())
}
