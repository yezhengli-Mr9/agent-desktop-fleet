//go:build integration

package integration

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/CodeGeek04/agent-desktop-fleet/internal/fleet"
	"github.com/CodeGeek04/agent-desktop-fleet/internal/runner"
	"github.com/CodeGeek04/agent-desktop-fleet/internal/smolvm"
)

// This experiment requires a disposable KVM host. Use a fresh fleet with no other workload.
func TestMCPWarmPairExperiment(t *testing.T) {
	if os.Getenv("ADF_WARM_PAIR_EXPERIMENT") != "1" {
		t.Skip("set ADF_WARM_PAIR_EXPERIMENT=1 on a disposable KVM host")
	}
	runDesktopPairExperiment(t, true)
}

func TestMCPColdPairExperiment(t *testing.T) {
	if os.Getenv("ADF_COLD_PAIR_EXPERIMENT") != "1" {
		t.Skip("set ADF_COLD_PAIR_EXPERIMENT=1 on a disposable KVM host")
	}
	runDesktopPairExperiment(t, false)
}

func runDesktopPairExperiment(t *testing.T, warm bool) {
	t.Helper()
	smol := smolvmBin(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	manager := fleet.NewManager(smolvm.New(smol, runner.Exec{}), nil)
	if desktops, err := manager.List(ctx); err != nil || len(desktops) != 0 {
		t.Fatalf("experiment requires an initially empty fleet; desktops=%+v err=%v", desktops, err)
	}
	if !warm {
		state, err := manager.TemplateState(ctx)
		if err != nil || state != "missing" {
			t.Fatalf("cold experiment requires a missing template; state=%q err=%v", state, err)
		}
	}
	bin := filepath.Join(t.TempDir(), "adf")
	commands := []*exec.Cmd{exec.CommandContext(ctx, "go", "build", "-o", bin, "../../cmd/adf")}
	if warm {
		commands = append(commands, exec.CommandContext(ctx, bin, "--smolvm", smol, "init"))
	}
	for _, cmd := range commands {
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", cmd.Args[0], err, output)
		}
	}

	connect := func(t *testing.T) *mcp.ClientSession {
		t.Helper()
		cmd := exec.Command(bin, "--smolvm", smol, "mcp", "--isolated")
		cmd.Stderr = os.Stderr
		client := mcp.NewClient(&mcp.Implementation{Name: "warm-pair-experiment", Version: "0"}, nil)
		cs, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd, TerminateDuration: 20 * time.Second}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cs.Close() })
		return cs
	}

	// Run both modes in both orders. The first matched pair is recorded but not
	// included in the summary, so the first-ever branch does not favor one mode.
	blocks := 7
	if !warm {
		blocks = 1
	}
	for block := range blocks {
		modes := []string{"serial", "concurrent"}
		if !warm {
			modes = []string{"concurrent"}
		}
		if block%2 != 0 {
			modes[0], modes[1] = modes[1], modes[0]
		}
		for _, mode := range modes {
			t.Run(fmt.Sprintf("%02d/%s", block, mode), func(t *testing.T) {
				a, b := connect(t), connect(t)
				start := time.Now()
				var sa, sb warmPairSample
				if mode == "concurrent" {
					ready := make(chan struct{})
					one, two := make(chan warmPairSample, 1), make(chan warmPairSample, 1)
					go func() { <-ready; one <- measureDesktopCreate(ctx, a) }()
					go func() { <-ready; two <- measureDesktopCreate(ctx, b) }()
					close(ready)
					sa, sb = <-one, <-two
				} else {
					sa, sb = measureDesktopCreate(ctx, a), measureDesktopCreate(ctx, b)
				}
				pairTime := time.Since(start)
				t.Logf("DESKTOP_PAIR warm=%t block=%d mode=%s a_ms=%d b_ms=%d pair_ms=%d", warm, block, mode,
					sa.elapsed.Milliseconds(), sb.elapsed.Milliseconds(), pairTime.Milliseconds())
				if sa.err != nil || sb.err != nil || sa.name == sb.name {
					t.Fatalf("create pair: A=%q (%v), B=%q (%v)", sa.name, sa.err, sb.name, sb.err)
				}

				for i, entry := range []struct {
					cs        *mcp.ClientSession
					own, peer string
				}{{a, sa.name, sb.name}, {b, sb.name, sa.name}} {
					res, err := entry.cs.CallTool(ctx, &mcp.CallToolParams{
						Name: "screenshot", Arguments: map[string]any{"desktop": entry.peer},
					})
					if err != nil || !res.IsError {
						t.Fatalf("session %d could target the other desktop: %+v %v", i, res, err)
					}
					title := fmt.Sprintf("adf-pair-%d-%d", block, i)
					for _, action := range []struct {
						tool string
						args map[string]any
					}{
						{"move_mouse", map[string]any{"x": 200 + i*400, "y": 300}},
						{"press_key", map[string]any{"keys": "ctrl+l"}},
						{"type_text", map[string]any{"text": "data:text/html,%3Ctitle%3E" + title + "%3C%2Ftitle%3E"}},
						{"press_key", map[string]any{"keys": "Return"}},
					} {
						action.args["desktop"], action.args["screenshot"] = entry.own, false
						res, err := entry.cs.CallTool(ctx, &mcp.CallToolParams{Name: action.tool, Arguments: action.args})
						if err != nil || res.IsError {
							t.Fatalf("%s: %+v %v", action.tool, res, err)
						}
					}
				}
				for i, name := range []string{sa.name, sb.name} {
					assertWindowTitle(t, ctx, manager, name, fmt.Sprintf("adf-pair-%d-%d", block, i))
					x, y, err := manager.Computer(name).CursorPosition(ctx)
					if err != nil || x != 200+i*400 || y != 300 {
						t.Fatalf("desktop %d pointer: (%d,%d), %v", i, x, y, err)
					}
				}
				if err := a.Close(); err != nil {
					t.Fatal(err)
				}
				assertWindowTitle(t, ctx, manager, sb.name, fmt.Sprintf("adf-pair-%d-1", block))
				if err := b.Close(); err != nil {
					t.Fatal(err)
				}
				if desktops, err := manager.List(ctx); err != nil || len(desktops) != 0 {
					t.Fatalf("desktop leak: desktops=%+v err=%v", desktops, err)
				}
			})
		}
	}
}

type warmPairSample struct {
	name    string
	elapsed time.Duration
	err     error
}

func measureDesktopCreate(ctx context.Context, cs *mcp.ClientSession) warmPairSample {
	start := time.Now()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "create_desktop", Arguments: map[string]any{}})
	sample := warmPairSample{elapsed: time.Since(start), err: err}
	if err != nil {
		return sample
	}
	if res.IsError {
		var details []string
		for _, content := range res.Content {
			if text, ok := content.(*mcp.TextContent); ok {
				details = append(details, text.Text)
			}
		}
		sample.err = fmt.Errorf("create_desktop failed: %s", strings.Join(details, "; "))
		return sample
	}
	content, _ := res.StructuredContent.(map[string]any)
	sample.name, _ = content["desktop"].(string)
	for _, c := range res.Content {
		if shot, ok := c.(*mcp.ImageContent); ok && sample.name != "" &&
			len(shot.Data) > 1024 && bytes.HasPrefix(shot.Data, []byte("\x89PNG\r\n\x1a\n")) {
			return sample
		}
	}
	sample.err = fmt.Errorf("expected a desktop name and real PNG")
	return sample
}

func assertWindowTitle(t *testing.T, ctx context.Context, manager *fleet.Manager, name, title string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		out, err := manager.Exec(ctx, name, "env", "DISPLAY=:1", "xdotool", "getactivewindow", "getwindowname")
		if err == nil && strings.Contains(string(out), title) {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("expected browser title %q, got %q (%v)", title, out, err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}
