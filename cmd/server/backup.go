package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/aryeko/meltedfunnel/internal/copier"
)

// backupPath is on the port for metrics, which is not for the public.
const backupPath = "/backup"

// backUp makes a backup and answers with its name.
func backUp(make func(context.Context) (string, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, err := make(r.Context())
		switch {
		case errors.Is(err, copier.ErrNotCopying):
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		default:
			fmt.Fprintln(w, name)
		}
	})
}

// askForBackup asks the server that runs on this machine for a backup, and waits for it.
func askForBackup(ctx context.Context, addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("METRICS_ADDR: %w", err)
	}
	if host == "" {
		host = "localhost"
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+net.JoinHostPort(host, port)+backupPath, nil)
	if err != nil {
		return err
	}
	fmt.Println("Making a backup. Events are still accepted meanwhile.")
	answer, err := http.DefaultClient.Do(r)
	if err != nil {
		return fmt.Errorf("ask the server: %w", err)
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(answer.Body)
	if err != nil {
		return err
	}
	text := strings.TrimSpace(string(body))
	if answer.StatusCode != http.StatusOK {
		return errors.New(text)
	}
	fmt.Println("Made the backup", text)
	return nil
}
