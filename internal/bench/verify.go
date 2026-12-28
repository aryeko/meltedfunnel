package bench

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"time"
)

// Verify sends every check to the server and returns an error for each wrong
// answer.
func Verify(ctx context.Context, serverURL string, checks []Check) error {
	if len(checks) == 0 {
		return errors.New("there are no checks to run")
	}
	if err := waitForServer(ctx, serverURL); err != nil {
		return fmt.Errorf("server not reachable: %w", err)
	}
	var wrong []error
	for _, c := range checks {
		if _, err := c.run(ctx, serverURL); err != nil {
			wrong = append(wrong, fmt.Errorf("%s, project %d: %w", c.Name, c.Project, err))
		}
	}
	return errors.Join(wrong...)
}

// queryClient waits longer than the server's own limit of 60 seconds. It keeps one
// connection for each of the benchmark's clients.
var queryClient = &http.Client{Timeout: 70 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 32}}

// run asks the server and compares the answer. It returns the time until the whole
// answer arrived.
func (c *Check) run(ctx context.Context, serverURL string) (time.Duration, error) {
	url := fmt.Sprintf("%s/api/projects/%d/query/", serverURL, c.Project)
	r, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(c.Request))
	if err != nil {
		return 0, err
	}
	r.Header.Set("Authorization", "Bearer "+c.ReadKey)
	r.Header.Set("Content-Type", "application/json")
	start := time.Now()
	response, err := queryClient.Do(r)
	if err != nil {
		return time.Since(start), err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	latency := time.Since(start)
	if err != nil {
		return latency, err
	}
	if response.StatusCode != http.StatusOK {
		return latency, fmt.Errorf("status %d: %s", response.StatusCode, body)
	}
	var got, want any
	if err := errors.Join(json.Unmarshal(body, &got), json.Unmarshal(c.Want, &want)); err != nil {
		return latency, err
	}
	if answer, ok := got.(map[string]any); ok { // only answers from the cache have these
		delete(answer, "is_cached")
		delete(answer, "last_refresh")
	}
	if !reflect.DeepEqual(got, want) {
		return latency, fmt.Errorf("got %s, want %s", shorten(body), shorten(c.Want))
	}
	return latency, nil
}

func shorten(b []byte) string {
	if len(b) > 300 {
		return string(b[:300]) + "..."
	}
	return string(b)
}

// waitForServer gives a server that was just started 15 seconds to answer.
func waitForServer(ctx context.Context, serverURL string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		r, err := http.NewRequestWithContext(ctx, "GET", serverURL, nil)
		if err != nil {
			return err
		}
		response, err := http.DefaultClient.Do(r)
		if err == nil {
			return response.Body.Close()
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(200 * time.Millisecond):
		}
	}
}
