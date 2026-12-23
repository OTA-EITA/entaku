package main

import (
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
)

//go:embed index.html
var page string

const csp = "default-src 'none'; script-src 'nonce-%s'; style-src 'unsafe-inline'; connect-src 'self'; img-src data:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"

const maxMeetings = 3

type app struct {
	agents    []Agent
	ask       Ask
	available func(string) bool
	// token は画面に埋める合い言葉。ほかのサイトから勝手に CLI を動かされないため
	token string
	// rooms は同時に進める会議の数を抑える。利用枠を一度に使い切らないため
	rooms chan struct{}
}

func newApp(agents []Agent, ask Ask, available func(string) bool) http.Handler {
	a := &app{agents: agents, ask: ask, available: available, token: rand.Text(), rooms: make(chan struct{}, maxMeetings)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", a.index)
	mux.HandleFunc("POST /api/ask", a.discuss)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if host != "127.0.0.1" && host != "localhost" {
			fail(w, 403, "このパソコンからだけ使えます")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func fail(w http.ResponseWriter, code int, message string) {
	w.Header().Set("content-type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func (a *app) index(w http.ResponseWriter, _ *http.Request) {
	type seat struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Maker string `json:"maker"`
		Hint  string `json:"hint"`
		Ready bool   `json:"ready"`
	}
	seats := []seat{}
	for _, g := range a.agents {
		seats = append(seats, seat{g.ID, g.Name, g.Maker, g.Hint, a.available(g.Bin)})
	}
	// json.Marshal は < を \u003c にするので、script の中に置いても閉じられない
	boot, err := json.Marshal(map[string]any{"token": a.token, "seats": seats})
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	nonce := rand.Text()
	h := w.Header()
	h.Set("content-type", "text/html; charset=utf-8")
	h.Set("cache-control", "no-store")
	h.Set("referrer-policy", "no-referrer")
	h.Set("content-security-policy", fmt.Sprintf(csp, nonce))
	strings.NewReplacer("__NONCE__", nonce, `"__BOOT__"`, string(boot)).WriteString(w, page)
}

func (a *app) discuss(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("x-entaku-token")), []byte(a.token)) != 1 {
		fail(w, 403, "画面を開き直してください")
		return
	}
	body := struct {
		Question string
		Rounds   *int
		Past     []Past
		Seats    []struct{ ID, Role string }
	}{}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 300_000)).Decode(&body); err != nil {
		if big := (*http.MaxBytesError)(nil); errors.As(err, &big) {
			fail(w, 413, "長すぎます")
		} else {
			fail(w, 400, "読めない形の質問です")
		}
		return
	}
	question := strings.TrimSpace(body.Question)
	if question == "" {
		fail(w, 400, "質問を書いてください")
		return
	}
	var seats []Seat
	for _, g := range a.agents {
		for _, p := range body.Seats {
			if p.ID == g.ID && a.available(g.Bin) {
				role := []rune(p.Role)
				seats = append(seats, Seat{Agent: g, Role: string(role[:min(200, len(role))])})
				break
			}
		}
	}
	if len(seats) == 0 {
		fail(w, 400, "席に着くエージェントを選んでください")
		return
	}
	rounds := 2
	if body.Rounds != nil {
		rounds = min(5, max(0, *body.Rounds))
	}
	select {
	case a.rooms <- struct{}{}:
		defer func() { <-a.rooms }()
	default:
		fail(w, 429, fmt.Sprintf("同時に進められる会議は%dつまでです。どれかが終わってから聞いてください", maxMeetings))
		return
	}

	w.Header().Set("content-type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("cache-control", "no-store")
	out, flush := json.NewEncoder(w), http.NewResponseController(w)
	emit := func(e Event) { out.Encode(e); flush.Flush() }
	m := Meeting{Question: question, Seats: seats, Rounds: rounds, Past: body.Past, Ask: a.ask, Emit: emit}
	if _, err := m.discuss(r.Context()); err != nil {
		emit(Event{Type: "fatal", Message: err.Error()})
	}
}
