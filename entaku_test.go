package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// 子プロセスの試験では、このテスト自身を CLI の代わりに動かす
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "cli" {
		fakeCLI(os.Args[2], os.Args[3:])
		return
	}
	os.Exit(m.Run())
}

func fakeCLI(mode string, args []string) {
	switch mode {
	case "echo":
		b, _ := io.ReadAll(os.Stdin)
		os.Stdout.WriteString("受:" + string(b))
	case "fail":
		os.Stderr.WriteString("未ログイン")
		os.Exit(3)
	case "system":
		b, _ := os.ReadFile(systemFile)
		os.Stdout.Write(b)
	case "hang":
		time.Sleep(time.Minute)
	case "parent": // 孫を残して待つ。孫は生きている間ファイルに書き続ける
		c := exec.Command(os.Args[0], "cli", "beat", args[0])
		c.Start()
		time.Sleep(time.Minute)
	case "beat":
		for range 600 {
			f, _ := os.OpenFile(args[0], os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			f.WriteString(".")
			f.Close()
			time.Sleep(50 * time.Millisecond)
		}
	}
}

func cli(args ...string) Agent {
	return Agent{ID: "x", Name: "X", Bin: os.Args[0], Args: append([]string{"cli"}, args...), Parse: func(l string) Chunk { return Chunk{Delta: l + "\n"} }}
}

func fakeSeats(ids ...string) (s []Seat) {
	for _, id := range ids {
		s = append(s, Seat{Agent: Agent{ID: id, Name: strings.ToUpper(id)}})
	}
	return s
}

type reply func(a Agent, system, prompt string) (string, error)

func meet(t *testing.T, question string, rounds int, f reply) (Result, []Event, error) {
	t.Helper()
	var events []Event
	m := Meeting{Question: question, Seats: fakeSeats("a", "b", "c"), Rounds: rounds,
		Ask:  func(_ context.Context, a Agent, s, p string, _ func(string)) (string, error) { return f(a, s, p) },
		Emit: func(e Event) { events = append(events, e) }}
	r, err := m.discuss(t.Context())
	return r, events, err
}

func TestStance(t *testing.T) {
	for raw, want := range map[string][2]string{
		"はい。\n[[立場: 一部賛成]]": {"はい。", "一部賛成"},
		"はい。　【立場：反対】 ":      {"はい。", "反対"},
		"印なし":               {"印なし", ""},
	} {
		if text, stance := splitStance(raw); text != want[0] || stance != want[1] {
			t.Errorf("%q → %q %q", raw, text, stance)
		}
	}
	for _, s := range []string{"はい。\n[", "はい。\n[[", "はい。\n[[立場: 賛"} {
		if got := visible(s); got != "はい。" {
			t.Errorf("書きかけが見えている: %q", got)
		}
	}
	if s := "配列は a[0] です"; visible(s) != s {
		t.Errorf("本文を削った: %q", visible(s))
	}
}

func TestFirstAnswersAreHidden(t *testing.T) {
	var mu sync.Mutex
	var prompts []string
	_, _, err := meet(t, "q", 1, func(a Agent, _, p string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		prompts = append(prompts, p)
		return a.ID + "の意見\n[[立場: 反対]]", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range prompts[:3] {
		if strings.Contains(p, "の意見") {
			t.Error("最初の答えの前に、ほかの席の意見が見えている")
		}
	}
	if !strings.Contains(prompts[3], "aの意見") || !strings.Contains(prompts[3], "cの意見") {
		t.Error("議論で前の発言が見えない")
	}
}

func TestStopsWhenAgreed(t *testing.T) {
	r, ev, _ := meet(t, "q", 3, func(Agent, string, string) (string, error) { return "x\n[[立場: 賛成]]", nil })
	if end := ev[len(ev)-1]; !r.Agreed || end.Rounds != 2 {
		t.Errorf("全員賛成で終わらない: %+v", end)
	}
	r, ev, _ = meet(t, "q", 3, func(a Agent, _, _ string) (string, error) {
		if a.ID == "b" {
			return "x\n[[立場: 反対]]", nil
		}
		return "x\n[[立場: 賛成]]", nil
	})
	if end := ev[len(ev)-1]; r.Agreed || end.Rounds != 4 {
		t.Errorf("割れたのに途中で終わった: %+v", end)
	}
}

func TestSurvivesFailure(t *testing.T) {
	down := errors.New("落ちた")
	r, ev, err := meet(t, "q", 3, func(a Agent, s, _ string) (string, error) {
		if a.ID == "b" || (a.ID == "a" && strings.Contains(s, "書記")) {
			return "", down
		}
		return "x\n[[立場: 賛成]]", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, turn := range r.Turns {
		if turn.Seat == "b" {
			t.Error("落ちた席の発言がある")
		}
	}
	clerk := ""
	for _, e := range ev {
		if e.Type == "summary" && e.Done {
			clerk = e.By
		}
	}
	if clerk != "C" {
		t.Errorf("書記が代わらない: %q", clerk)
	}
	if _, _, err := meet(t, "q", 3, func(Agent, string, string) (string, error) { return "", down }); err == nil || !strings.Contains(err.Error(), "誰も答えられません") {
		t.Errorf("全員落ちたときの扱い: %v", err)
	}
}

func TestMention(t *testing.T) {
	seats := fakeSeats("a", "b", "c")
	if got := mentioned("@B どう？", seats); len(got) != 1 || got[0].ID != "b" {
		t.Errorf("名指しが効かない: %v", got)
	}
	if got := mentioned("a@example.com に送る？", seats); len(got) != 3 {
		t.Errorf("メールアドレスを名指しと読んだ: %v", got)
	}
	r, ev, _ := meet(t, "@b どう？", 2, func(Agent, string, string) (string, error) { return "これが答え", nil })
	if r.Conclusion != "これが答え" {
		t.Errorf("結論: %q", r.Conclusion)
	}
	for _, e := range ev {
		if e.Type == "summary" {
			t.Error("1人だけなのに、まとめが付いた")
		}
	}
}

func TestParsers(t *testing.T) {
	for _, c := range []struct {
		parse func(string) Chunk
		line  string
		want  Chunk
	}{
		{parseClaude, `{"type":"stream_event","event":{"delta":{"type":"text_delta","text":"あ"}}}`, Chunk{Delta: "あ"}},
		{parseClaude, `{"type":"result","is_error":false,"result":"全文"}`, Chunk{Full: "全文"}},
		{parseClaude, `{"type":"result","is_error":true,"result":"上限"}`, Chunk{Err: "上限"}},
		{parseClaude, `壊れた行`, Chunk{}},
		{parseCodex, `{"type":"item.completed","item":{"id":"1","type":"agent_message","text":"い"}}`, Chunk{Full: "い"}},
		{parseCodex, `{"type":"item.completed","item":{"id":"1","type":"reasoning","text":"内緒"}}`, Chunk{}},
		{parseCodex, `{"type":"turn.failed","error":{"message":"上限"}}`, Chunk{Err: "上限"}},
		{parseGemini, `{"type":"message","role":"assistant","content":"う","delta":true}`, Chunk{Delta: "う"}},
		{parseGemini, `{"type":"message","role":"user","content":"質問"}`, Chunk{}},
	} {
		if got := c.parse(c.line); got != c.want {
			t.Errorf("%s → %+v", c.line, got)
		}
	}
}

func TestBuiltinSeatsAreReadOnly(t *testing.T) {
	want := map[string]string{"opus": "--safe-mode --tools  ", "codex": "--sandbox read-only", "gemini": "--approval-mode plan"}
	for _, a := range builtin() {
		if !strings.Contains(strings.Join(a.Args, " "), want[a.ID]) {
			t.Errorf("%s: %v", a.ID, a.Args)
		}
	}
}

func TestConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.json")
	write := func(s string) { os.WriteFile(path, []byte(s), 0o600) }
	write(`{"agents":[{"id":"local","name":"手元","command":["ollama","run","x"]}]}`)
	got, err := loadAgents(path)
	if err != nil || len(got) != 6 || got[5].Bin != "ollama" || len(got[5].Args) != 2 {
		t.Errorf("%v %+v", err, got)
	}
	write(`{"agents":[{"id":"local"}]}`)
	if _, err := loadAgents(path); err == nil {
		t.Error("足りない設定を通した")
	}
	if got, err := loadAgents(path + ".none"); err != nil || len(got) != 5 {
		t.Errorf("設定なし: %v", err)
	}
}

func TestCLI(t *testing.T) {
	ask := askCLI(time.Minute)
	none := func(string) {}
	if got, err := ask(t.Context(), cli("echo"), "指示", "こんにちは", none); err != nil || got != "受:指示\n\nこんにちは" {
		t.Errorf("標準入力: %q %v", got, err)
	}
	sys := cli("system")
	sys.SystemFile = true
	role := "役割: \"%PATH%\" & 改行\n2行目"
	if got, err := ask(t.Context(), sys, role, "q", none); err != nil || got != role {
		t.Errorf("指示のファイル: %q %v", got, err)
	}
	if _, err := ask(t.Context(), cli("fail"), "", "", none); err == nil || !strings.Contains(err.Error(), "未ログイン") {
		t.Errorf("異常終了: %v", err)
	}
	if _, err := askCLI(200*time.Millisecond)(t.Context(), cli("hang"), "", "", none); err == nil || !strings.Contains(err.Error(), "待っても") {
		t.Errorf("時間切れ: %v", err)
	}
}

func TestStopKillsGrandchildren(t *testing.T) {
	beat := filepath.Join(t.TempDir(), "beat")
	size := func() int64 {
		if s, err := os.Stat(beat); err == nil {
			return s.Size()
		}
		return 0
	}
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for i := 0; i < 200 && size() == 0; i++ {
			time.Sleep(50 * time.Millisecond)
		}
		cancel()
	}()
	if _, err := askCLI(time.Minute)(ctx, cli("parent", beat), "", "", func(string) {}); !errors.Is(err, errStopped) {
		t.Fatalf("中止: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	before := size()
	if before == 0 {
		t.Fatal("孫が動いていない")
	}
	time.Sleep(400 * time.Millisecond)
	if after := size(); after != before {
		t.Errorf("止めたあとも孫が動いている: %d → %d", before, after)
	}
}

func TestServer(t *testing.T) {
	block := make(chan struct{})
	ask := func(ctx context.Context, _ Agent, _, p string, _ func(string)) (string, error) {
		if strings.Contains(p, "待つ") {
			block <- struct{}{}
			<-ctx.Done()
			return "", ctx.Err()
		}
		return "x\n[[立場: 賛成]]", nil
	}
	agents := []Agent{{ID: "a", Name: "</script>"}, {ID: "b", Name: "B"}}
	srv := httptest.NewServer(newApp(agents, ask, func(string) bool { return true }))
	defer srv.Close()

	res, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	html := string(b)
	if strings.Contains(html, "__NONCE__") || strings.Contains(html, "__BOOT__") || strings.Count(html, "</script>") != 1 {
		t.Error("画面の差し込みがおかしい")
	}
	token := regexp.MustCompile(`"token":"([^"]+)"`).FindStringSubmatch(html)[1]

	post := func(ctx context.Context, token, host, body string) *http.Response {
		req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL+"/api/ask", strings.NewReader(body))
		req.Header.Set("x-entaku-token", token)
		req.Host = host
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	const ok = `{"question":"q","seats":[{"id":"a"},{"id":"b"}]}`
	for name, c := range map[string]struct {
		token, host, body string
		code              int
	}{
		"合い言葉なし":   {"", "127.0.0.1", ok, 403},
		"別の Host":  {token, "evil.example", ok, 403},
		"知らない席":    {token, "127.0.0.1", `{"question":"q","seats":[{"id":"../sh"}]}`, 400},
		"質問なし":     {token, "127.0.0.1", `{"seats":[{"id":"a"}]}`, 400},
		"壊れた JSON": {token, "127.0.0.1", `{`, 400},
		"長すぎる":     {token, "127.0.0.1", `{"question":"` + strings.Repeat("a", 300_001) + `"}`, 413},
	} {
		res := post(t.Context(), c.token, c.host, c.body)
		res.Body.Close()
		if res.StatusCode != c.code {
			t.Errorf("%s: %d", name, res.StatusCode)
		}
	}

	// 上限まで同時に開け、その次は断り、1つ閉じたら空く
	ctx, cancel := context.WithCancel(t.Context())
	const wait = `{"question":"待つ","seats":[{"id":"a"}]}`
	first := post(ctx, token, "localhost", wait)
	<-block
	for range maxMeetings - 1 {
		defer post(t.Context(), token, "localhost", wait).Body.Close()
		<-block
	}
	res = post(t.Context(), token, "localhost", ok)
	res.Body.Close()
	if res.StatusCode != 429 {
		t.Errorf("上限を超えて開けた: %d", res.StatusCode)
	}
	cancel()
	first.Body.Close()
	for range 100 {
		if res = post(t.Context(), token, "localhost", ok); res.StatusCode == 200 {
			break
		}
		res.Body.Close()
		time.Sleep(20 * time.Millisecond)
	}
	defer res.Body.Close()
	var last Event
	for sc := bufio.NewScanner(res.Body); sc.Scan(); {
		last = Event{}
		if err := json.Unmarshal(sc.Bytes(), &last); err != nil {
			t.Fatal(err)
		}
	}
	if last.Type != "end" || !last.Agreed || last.Rounds != 2 {
		t.Errorf("最後の知らせ: %+v", last)
	}
}
