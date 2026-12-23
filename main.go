// entaku は、1つの質問に複数の AI エージェントが答え、互いに議論して結論を出す円卓
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const answerTimeout = 180 * time.Second

// version はパッケージを作るときに -X で入れる。関数で初期化すると、入れた値が消える
var version string

// currentVersion は、go install で入れたときはモジュールの版を返す
func currentVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		return strings.TrimPrefix(info.Main.Version, "v")
	}
	return "dev"
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("entaku", flag.ContinueOnError)
	seats := fs.String("seats", "", "")
	rounds := fs.Int("rounds", 2, "")
	port := fs.Int("port", 0, "")
	noOpen := fs.Bool("no-open", false, "")
	showVersion := fs.Bool("version", false, "")
	agents, err := loadAgents("entaku.config.json")
	if err != nil {
		return err
	}
	fs.Usage = func() { usage(agents) }
	// flag は最初の引数で止まるので、質問のあとに書いたオプションも読む
	var words []string
	for rest := args; ; {
		if err := fs.Parse(rest); errors.Is(err, flag.ErrHelp) {
			return nil
		} else if err != nil {
			return errors.New("オプションを確かめてください")
		}
		if fs.NArg() == 0 {
			break
		}
		words, rest = append(words, fs.Arg(0)), fs.Args()[1:]
	}
	if *showVersion {
		fmt.Println("entaku", currentVersion())
		return nil
	}
	if len(words) == 0 || slices.Equal(words, []string{"serve"}) {
		return serve(ctx, agents, *port, !*noOpen)
	}
	return ask(ctx, agents, strings.Join(words, " "), *seats, *rounds)
}

func usage(agents []Agent) {
	fmt.Print(`使い方:
  entaku [--port 4747] [--no-open]                画面を開く
  entaku "質問" [--seats opus,codex] [--rounds 2]  ターミナルで聞く

席:
`)
	for _, a := range agents {
		if available(a.Bin) {
			fmt.Printf("  ● %-8s %s\n", a.ID, a.Name)
		} else {
			fmt.Printf("  ○ %-8s %s（%s）\n", a.ID, a.Name, a.Hint)
		}
	}
}

func listen(port int) (net.Listener, error) {
	if port != 0 {
		return net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	}
	if l, err := net.Listen("tcp", "127.0.0.1:4747"); err == nil {
		return l, nil
	}
	return net.Listen("tcp", "127.0.0.1:0")
}

func serve(ctx context.Context, agents []Agent, port int, open bool) error {
	l, err := listen(port)
	if err != nil {
		return err
	}
	// 終わるときは、動いている AI を止めてから抜ける
	var busy sync.WaitGroup
	h := newApp(agents, askCLI(answerTimeout), available)
	srv := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			busy.Add(1)
			defer busy.Done()
			h.ServeHTTP(w, r)
		}),
	}
	url := "http://" + l.Addr().String()
	fmt.Printf("円卓を開きました: %s\n終わるときは Ctrl+C\n", url)
	if open {
		openBrowser(url)
	}
	context.AfterFunc(ctx, func() { srv.Close() })
	err = srv.Serve(l)
	busy.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func openBrowser(url string) {
	cmd := exec.Command("xdg-open", url)
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	}
	// 開けなくても、表示した URL から使える
	if cmd.Start() == nil {
		go cmd.Wait()
	}
}

func ask(ctx context.Context, agents []Agent, question, want string, rounds int) error {
	var ids []string
	if want != "" {
		ids = strings.Split(want, ",")
	}
	for _, id := range ids {
		if !slices.ContainsFunc(agents, func(a Agent) bool { return a.ID == id }) {
			return fmt.Errorf("知らない席: %s", id)
		}
	}
	var seats []Seat
	for _, a := range agents {
		if available(a.Bin) && (ids == nil || slices.Contains(ids, a.ID)) {
			seats = append(seats, Seat{Agent: a})
		}
	}
	if len(seats) == 0 {
		return errors.New("使えるエージェントがいません")
	}
	_, err := Meeting{Question: question, Seats: seats, Rounds: rounds, Ask: askCLI(answerTimeout), Emit: show}.discuss(ctx)
	return err
}

func show(e Event) {
	switch {
	case e.Type == "round":
		fmt.Printf("\n━━ %s ━━\n", e.Label)
	case e.Type == "turn" && e.Turn.Stance != "":
		fmt.Printf("\n【%s】（%s）\n%s\n", e.Turn.Name, e.Turn.Stance, e.Turn.Text)
	case e.Type == "turn":
		fmt.Printf("\n【%s】\n%s\n", e.Turn.Name, e.Turn.Text)
	case e.Type == "error":
		fmt.Printf("\n【%s】席を外しました: %s\n", e.Seat, e.Message)
	case e.Type == "summary" && e.Done:
		fmt.Printf("\n━━ まとめ（書記: %s）━━\n%s\n", e.By, e.Text)
	}
}
