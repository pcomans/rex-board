package board

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// Client invokes the user's Vercel CLI. Run is replaceable in unit tests.
type Client struct {
	config Config
	Vercel string
	Run    func(context.Context, ...string) ([]byte, error)
}

func NewClient(c Config) *Client {
	return &Client{config: c, Vercel: "vercel"}
}

func (c *Client) command(ctx context.Context, args ...string) *exec.Cmd {
	args = append([]string{"board"}, args...)
	args = append(args, "--url", c.config.URL)
	if c.config.Scope != "" {
		args = append(args, "--scope", c.config.Scope)
	}
	cmd := exec.CommandContext(ctx, c.Vercel, args...)
	cmd.WaitDelay = 2 * time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
	return cmd
}

func (c *Client) output(ctx context.Context, args ...string) ([]byte, error) {
	if c.Run != nil {
		return c.Run(ctx, args...)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := c.command(ctx, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("vercel board %s: %w: %s", strings.Join(args, " "), err, msg)
		}
		return nil, fmt.Errorf("vercel board %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

// Actor resolves a profile to its full Board identity.
func (c *Client) Actor(ctx context.Context, profile string) (string, error) {
	out, err := c.output(ctx, "whoami", "--as", profile, "--json")
	if err != nil {
		return "", err
	}
	var me struct{ Actor string }
	if json.Unmarshal(out, &me) != nil || me.Actor == "" {
		return "", fmt.Errorf("missing Board actor for %s", profile)
	}
	return me.Actor, nil
}

// Cursor captures a channel's current event position before reconciliation.
func (c *Client) Cursor(ctx context.Context, channel string) (string, error) {
	out, err := c.output(ctx, "read", channel, "--json", "--limit", "1")
	if err != nil {
		return "", err
	}
	var answer struct {
		Cursor string `json:"cursor"`
	}
	if err := json.Unmarshal(out, &answer); err != nil || answer.Cursor == "" {
		return "", fmt.Errorf("parse Board channel cursor")
	}
	return answer.Cursor, nil
}

// Threads follows the channel's older pages, keeping the first page's
// event cursor. Tailing that cursor won't replay the roots we just read.
func (c *Client) Threads(ctx context.Context, channel string) ([]Message, string, error) {
	var roots []Message
	var cursor, before string
	seen := map[string]bool{}
	for {
		args := []string{"read", channel, "--json", "--limit", "50"}
		if before != "" {
			args = append(args, "--before", before)
		}
		out, err := c.output(ctx, args...)
		if err != nil {
			return nil, "", err
		}
		var page struct {
			Threads []struct {
				Message Message `json:"message"`
			} `json:"threads"`
			Cursor string `json:"cursor"`
			Older  string `json:"older"`
		}
		if json.Unmarshal(out, &page) != nil || page.Threads == nil || (cursor == "" && page.Cursor == "") || seen[page.Older] {
			return nil, "", fmt.Errorf("parse Board channel threads")
		}
		if cursor == "" {
			cursor = page.Cursor
		}
		for _, thread := range page.Threads {
			roots = append(roots, thread.Message)
		}
		if page.Older == "" {
			return roots, cursor, nil
		}
		before = page.Older
		seen[before] = true
	}
}

// Tasks lists one configured channel, following Board's cursor pagination.
func (c *Client) Tasks(ctx context.Context, channel string) ([]TaskView, error) {
	var all []TaskView
	after := ""
	seen := map[string]bool{}
	for {
		args := []string{"tasks", channel, "--state", "all", "--json", "--limit", "50"}
		if after != "" {
			args = append(args, "--after", after)
		}
		out, err := c.output(ctx, args...)
		if err != nil {
			return nil, err
		}
		var page struct {
			Tasks  []TaskView `json:"tasks"`
			Cursor string     `json:"cursor"`
		}
		if err := json.Unmarshal(out, &page); err != nil || page.Tasks == nil {
			return nil, fmt.Errorf("invalid Board task listing for %s", channel)
		}
		for _, t := range page.Tasks {
			if t.ID() != "" {
				all = append(all, t)
			}
		}
		if len(page.Tasks) < 50 || page.Cursor == "" || page.Cursor == after || seen[page.Cursor] {
			return all, nil
		}
		seen[page.Cursor] = true
		after = page.Cursor
	}
}

// Thread reads a root, including ordinary discussions with no task state.
func (c *Client) Thread(ctx context.Context, id string) (TaskView, error) {
	out, err := c.output(ctx, "read", id, "--json")
	if err != nil {
		return TaskView{}, err
	}
	var t TaskView
	if err := json.Unmarshal(out, &t); err != nil || t.ID() != id {
		return TaskView{}, fmt.Errorf("parse Board thread %s", id)
	}
	return t, nil
}

func (c *Client) Task(ctx context.Context, id string) (TaskView, error) {
	t, err := c.Thread(ctx, id)
	if err == nil && t.Task.State == "" {
		return TaskView{}, fmt.Errorf("parse Board task %s", id)
	}
	return t, err
}

// Claim claims a particular task under profile and returns its actual lease.
func (c *Client) Claim(ctx context.Context, id, profile string, lease time.Duration) (TaskView, error) {
	return c.taskWrite(ctx, "claim", id, profile, fmt.Sprintf("%ds", int(lease/time.Second)))
}

// ErrClaimLost means the renewal positively identified a different owner.
var ErrClaimLost = errors.New("Board claim belongs to another actor")

// Renew extends an existing claim under the same Board profile.
func (c *Client) Renew(ctx context.Context, id, profile, actor string, lease time.Duration) (string, error) {
	t, err := c.taskWrite(ctx, "renew", id, profile, fmt.Sprintf("%ds", int(lease/time.Second)))
	if err != nil {
		return "", err
	}
	if t.Task.Claim != nil && t.Task.Claim.Actor != "" && t.Task.Claim.Actor != actor {
		return "", ErrClaimLost
	}
	if actor == "" || t.Task.State != "claimed" || t.Task.Claim == nil || t.Task.Claim.Actor != actor {
		return "", fmt.Errorf("Board renewal did not confirm the owner of task %s", id)
	}
	return t.Task.Claim.Until, nil
}

func (c *Client) Release(ctx context.Context, id, profile string) error {
	_, err := c.taskWrite(ctx, "release", id, profile, "")
	return err
}

func (c *Client) taskWrite(ctx context.Context, action, id, profile, lease string) (TaskView, error) {
	args := []string{"tasks", action, id, "--as", profile, "--json"}
	if lease != "" && (action == "claim" || action == "renew") {
		args = append(args, "--lease", lease)
	}
	out, err := c.output(ctx, args...)
	if err != nil {
		return TaskView{}, err
	}
	var answer struct {
		Task  TaskView `json:"task"`
		Claim *Claim   `json:"claim"`
	}
	if err := json.Unmarshal(out, &answer); err != nil || answer.Task.ID() != id {
		return TaskView{}, fmt.Errorf("parse Board task %s result", action)
	}
	// The nested task owns the actor. The sparse top-level claim only carries
	// epoch/expiry and must never erase it.
	if answer.Claim != nil && answer.Claim.Until != "" && answer.Task.Task.Claim != nil {
		answer.Task.Task.Claim.Until = answer.Claim.Until
	}
	if action == "claim" && (answer.Task.Task.State != "claimed" || answer.Task.Task.Claim == nil || answer.Task.Task.Claim.Actor == "") {
		return TaskView{}, fmt.Errorf("Board claim %s returned no owned claim", id)
	}
	return answer.Task, nil
}

// Tail streams a single exact channel until ctx ends. No process is left
// behind: CommandContext kills tail, and the returned error channel closes
// only after Wait has reaped it.
func (c *Client) Tail(ctx context.Context, channel, after string) (<-chan Event, <-chan error) {
	events := make(chan Event, 64)
	done := make(chan error, 1)
	args := []string{"tail", channel, "--json"}
	if after != "" {
		args = append(args, "--after", after)
	}
	tailCtx, cancel := context.WithCancel(ctx)
	cmd := c.command(tailCtx, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		close(events)
		done <- err
		close(done)
		return events, done
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		cancel()
		close(events)
		done <- err
		close(done)
		return events, done
	}
	go func() {
		defer cancel()
		defer close(events)
		defer close(done)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64*1024), 2*1024*1024)
		for scanner.Scan() {
			var e Event
			if json.Unmarshal(scanner.Bytes(), &e) != nil || e.Type == "" {
				continue // unstable external records fail quietly, never stopping other channels
			}
			select {
			case events <- e:
			case <-ctx.Done():
			}
			if ctx.Err() != nil {
				break
			}
		}
		err := scanner.Err()
		if err == nil {
			err = cmd.Wait()
		} else {
			// A live tail cannot exit on its own after its reader stops.
			cancel()
			_ = stdout.Close()
			_ = cmd.Wait()
		}
		if ctx.Err() != nil {
			done <- nil
			return
		}
		if err != nil && stderr.Len() > 0 {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
		}
		done <- err
	}()
	return events, done
}
