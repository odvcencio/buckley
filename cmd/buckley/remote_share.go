package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func runRemoteShare(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: buckley remote share <create|view|send|revoke> --url URL --session ID [flags]")
	}
	fs := flag.NewFlagSet("remote share "+args[0], flag.ContinueOnError)
	var opts remoteBaseOptions
	registerRemoteBaseFlags(fs, &opts)
	session := fs.String("session", "", "Session ID")
	id := fs.String("id", "", "Invitation ID (use BUCKLEY_SHARE_TOKEN for view and send)")
	recipient := fs.String("recipient", "", "Authenticated recipient name")
	access := fs.String("access", "view", "Grant view or control access")
	ttl := fs.Duration("ttl", time.Hour, "Lifetime from 1s to 24h, expires on server restart")
	input := fs.String("message", "", "Plain input to send with control access")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if err := validateRemoteBaseOptions(opts); err != nil {
		return err
	}
	if strings.TrimSpace(opts.BaseURL) == "" || !validShareID(*session) || fs.NArg() != 0 {
		return errors.New("provide --url and --session")
	}
	endpoint := "/sessions/" + url.PathEscape(*session) + "/shares"
	var token string
	var body any
	method := http.MethodPost
	switch args[0] {
	case "create":
		if strings.TrimSpace(*recipient) == "" || (*access != "view" && *access != "control") || *ttl < time.Second || *ttl > 24*time.Hour {
			return errors.New("provide --recipient, --access view or control, and a --ttl from 1s to 24h")
		}
		body = map[string]any{"recipient": *recipient, "access": *access, "ttlSeconds": int(*ttl / time.Second)}
	case "view", "send", "revoke":
		if !validShareID(*id) {
			return errors.New("provide --id with the invitation ID")
		}
		endpoint += "/" + url.PathEscape(*id)
		if args[0] == "revoke" {
			method = http.MethodDelete
			break
		}
		token = strings.TrimSpace(os.Getenv("BUCKLEY_SHARE_TOKEN"))
		if token == "" {
			return errors.New("set BUCKLEY_SHARE_TOKEN to the invitation token")
		}
		if args[0] == "view" {
			method = http.MethodGet
			endpoint += "/messages"
		} else {
			if strings.TrimSpace(*input) == "" || strings.HasPrefix(strings.TrimSpace(*input), "/") {
				return errors.New("provide plain input with --message")
			}
			endpoint += "/commands"
			body = map[string]any{"content": *input}
		}
	default:
		return fmt.Errorf("unknown remote share subcommand %q", args[0])
	}
	client, err := newRemoteClient(opts)
	if err != nil {
		return err
	}
	defer client.Close()
	return client.shareRequest(context.Background(), method, endpoint, token, body, os.Stdout)
}

func validShareID(id string) bool {
	return strings.TrimSpace(id) != "" && id != "." && id != ".." && !strings.ContainsAny(id, "/\\?#%")
}

func (c *remoteClient) shareRequest(ctx context.Context, method, endpoint, token string, body any, out io.Writer) error {
	var payload bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&payload).Encode(body); err != nil {
			return err
		}
	}
	req, err := c.newRequest(ctx, method, endpoint, &payload)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("X-Buckley-Session-Token", token)
	}
	// The invitation must never follow a redirect to another endpoint.
	client := *c.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("session share failed (%s)", resp.Status)
	}
	if resp.StatusCode == http.StatusNoContent {
		return nil
	}
	var result json.RawMessage
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&result); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}
