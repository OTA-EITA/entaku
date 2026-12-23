package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type Chunk struct{ Delta, Full, Err string }

type Agent struct {
	ID, Name, Maker, Bin, Hint string
	Args                       []string
	// SystemFile が真なら指示を systemFile に書いて渡し、偽なら標準入力の先頭に付ける。
	// どちらも引数には入れない。ps から見え、Windows の .cmd では改行や記号が崩れるため
	SystemFile bool
	Parse      func(line string) Chunk
}

const systemFile = "system.txt"

func parseClaude(line string) Chunk {
	var e struct {
		Type, Subtype, Result string
		IsError               bool `json:"is_error"`
		Event                 struct {
			Delta struct{ Type, Text string }
		}
	}
	if json.Unmarshal([]byte(line), &e) != nil {
		return Chunk{}
	}
	switch {
	case e.Type == "stream_event" && e.Event.Delta.Type == "text_delta":
		return Chunk{Delta: e.Event.Delta.Text}
	case e.Type == "result" && e.IsError:
		return Chunk{Err: or(e.Result, e.Subtype, "error")}
	case e.Type == "result":
		return Chunk{Full: e.Result}
	}
	return Chunk{}
}

func parseCodex(line string) Chunk {
	var e struct {
		Type  string
		Item  struct{ Type, Text string }
		Error struct{ Message string }
	}
	if json.Unmarshal([]byte(line), &e) != nil {
		return Chunk{}
	}
	switch {
	case e.Type == "item.completed" && e.Item.Type == "agent_message":
		return Chunk{Full: e.Item.Text}
	case e.Type == "turn.failed":
		return Chunk{Err: or(e.Error.Message, e.Type)}
	}
	return Chunk{}
}

func parseGemini(line string) Chunk {
	var e struct {
		Type, Role, Content, Status string
		Delta                       bool
		Error                       struct{ Message string }
	}
	if json.Unmarshal([]byte(line), &e) != nil {
		return Chunk{}
	}
	switch {
	case e.Type == "message" && e.Role == "assistant" && e.Delta:
		return Chunk{Delta: e.Content}
	case e.Type == "message" && e.Role == "assistant":
		return Chunk{Full: e.Content}
	case e.Type == "result" && e.Status == "error":
		return Chunk{Err: or(e.Error.Message, "error")}
	}
	return Chunk{}
}

func or(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

func claude(id, name string) Agent {
	return Agent{
		ID: id, Name: name, Maker: "claude", Bin: "claude", SystemFile: true, Parse: parseClaude,
		Hint: "Claude Code を入れて claude でログイン",
		Args: []string{"-p", "--safe-mode", "--tools", "", "--no-session-persistence", "--model", id,
			"--system-prompt-file", systemFile, "--output-format", "stream-json", "--include-partial-messages", "--verbose"},
	}
}

func builtin() []Agent {
	return []Agent{
		claude("opus", "Claude Opus"),
		claude("sonnet", "Claude Sonnet"),
		claude("haiku", "Claude Haiku"),
		{ID: "codex", Name: "Codex", Maker: "codex", Bin: "codex", Parse: parseCodex,
			Hint: "Codex CLI を入れて codex login",
			Args: []string{"exec", "--json", "--ephemeral", "--skip-git-repo-check", "--sandbox", "read-only", "-"}},
		{ID: "gemini", Name: "Gemini", Maker: "gemini", Bin: "gemini", Parse: parseGemini,
			Hint: "Gemini CLI を入れて gemini でログイン",
			Args: []string{"--approval-mode", "plan", "--skip-trust", "--output-format", "stream-json"}},
	}
}

// loadAgents は、標準入力を読んで標準出力に答えを書く CLI を設定ファイルから足す
func loadAgents(path string) ([]Agent, error) {
	agents := builtin()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return agents, nil
	} else if err != nil {
		return nil, err
	}
	var conf struct {
		Agents []struct {
			ID, Name string
			Command  []string
		}
	}
	if err := json.Unmarshal(b, &conf); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for _, a := range conf.Agents {
		if a.ID == "" || a.Name == "" || len(a.Command) == 0 {
			return nil, fmt.Errorf("%s: agents には id・name・command（配列）が要ります", path)
		}
		agents = append(agents, Agent{ID: a.ID, Name: a.Name, Maker: a.ID, Bin: a.Command[0], Args: a.Command[1:],
			Parse: func(l string) Chunk { return Chunk{Delta: l + "\n"} }, Hint: a.Command[0] + " が見つかりません"})
	}
	return agents, nil
}

func available(bin string) bool {
	_, err := exec.LookPath(bin)
	return err == nil
}

var nested = regexp.MustCompile(`(?i)^(CLAUDECODE=|CLAUDE_CODE_(ENTRYPOINT|SESSION|SSE|CHILD))`)

// cleanEnv は、親が Claude Code でも入れ子の会話として扱われないようにする
func cleanEnv() (env []string) {
	for _, kv := range os.Environ() {
		if !nested.MatchString(kv) {
			env = append(env, kv)
		}
	}
	return env
}

// lines は書き込みを行に分けて渡す
type lines struct {
	buf bytes.Buffer
	fn  func(string)
}

func (l *lines) Write(p []byte) (int, error) {
	l.buf.Write(p)
	for {
		i := bytes.IndexByte(l.buf.Bytes(), '\n')
		if i < 0 {
			return len(p), nil
		}
		l.fn(strings.TrimRight(string(l.buf.Next(i+1)), "\r\n"))
	}
}

func (l *lines) flush() {
	if l.buf.Len() > 0 {
		l.fn(l.buf.String())
		l.buf.Reset()
	}
}

// tail は最後の数百バイトだけを残す
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if n := len(t.b) - 2000; n > 0 {
		t.b = append([]byte(nil), t.b[n:]...)
	}
	return len(p), nil
}

type Ask func(ctx context.Context, a Agent, system, prompt string, onText func(string)) (string, error)

var errStopped = errors.New("中止しました")

func askCLI(timeout time.Duration) Ask {
	return func(parent context.Context, a Agent, system, prompt string, onText func(string)) (string, error) {
		if parent.Err() != nil {
			return "", errStopped
		}
		bin, err := exec.LookPath(a.Bin)
		if err != nil {
			return "", err
		}
		if bin, err = filepath.Abs(bin); err != nil {
			return "", err
		}
		// 空のフォルダで動かし、手元のファイルや CLAUDE.md / AGENTS.md を読ませない
		dir, err := os.MkdirTemp("", "entaku-")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(dir)
		if a.SystemFile {
			if err := os.WriteFile(filepath.Join(dir, systemFile), []byte(system), 0o600); err != nil {
				return "", err
			}
		} else {
			prompt = system + "\n\n" + prompt
		}

		ctx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()
		var text, failed string
		out := &lines{fn: func(l string) {
			c := a.Parse(l)
			if c.Err != "" {
				failed = c.Err
			}
			if c.Delta != "" {
				text += c.Delta
				onText(text)
			}
			if c.Full != "" {
				text = c.Full
				onText(text)
			}
		}}
		errOut := &tail{}
		cmd := exec.CommandContext(ctx, bin, a.Args...)
		cmd.Dir, cmd.Env = dir, cleanEnv()
		cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(prompt), out, errOut
		cmd.WaitDelay = 3 * time.Second
		ownGroup(cmd)
		cmd.Cancel = func() error { return killTree(cmd) }
		err = cmd.Run()
		out.flush()
		text = strings.TrimSpace(text)
		switch {
		case parent.Err() != nil:
			return "", errStopped
		case ctx.Err() != nil:
			return "", fmt.Errorf("%.0f秒待っても答えが終わりませんでした", timeout.Seconds())
		case failed != "":
			return "", errors.New(failed)
		case err != nil && !errors.Is(err, exec.ErrWaitDelay):
			return "", errors.New(or(strings.TrimSpace(strings.ToValidUTF8(string(errOut.b), "")), err.Error()))
		case text == "":
			return "", errors.New("答えが空でした")
		}
		return text, nil
	}
}
