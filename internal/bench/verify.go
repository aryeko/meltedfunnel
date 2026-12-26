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
		if err := c.run(ctx, serverURL); err != nil {
			wrong = append(wrong, fmt.Errorf("%s, project %d: %w", c.Name, c.Project, err))
		}
	}
	return errors.Join(wrong...)
}

func (c *Check) run(ctx context.Context, serverURL string) error {
	url := fmt.Sprintf("%s/api/projects/%d/query/", serverURL, c.Project)
	r, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(c.Request))
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", "Bearer "+c.ReadKey)
	r.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(r)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d: %s", response.StatusCode, body)
	}
	var got, want any
	if err := errors.Join(json.Unmarshal(body, &got), json.Unmarshal(c.Want, &want)); err != nil {
		return err
	}
	if !reflect.DeepEqual(got, want) {
		return fmt.Errorf("got %s, want %s", shorten(body), shorten(c.Want))
	}
	return nil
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
