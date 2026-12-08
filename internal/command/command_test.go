package command

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sparklecomputer/sparkle-cli/internal/apitest"
	"github.com/sparklecomputer/sparkle-go/sparkle"
	"github.com/zalando/go-keyring"
)

func TestMain(m *testing.M) {
	// No test may reach the keychain of whoever runs it.
	keyring.MockInitWithError(errors.New("a test used the keychain"))
	os.Exit(m.Run())
}

// buffer is a bytes.Buffer two goroutines can share.
type buffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *buffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

func (b *buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// shell runs commands against a stand-in API, with credentials of its own.
type shell struct {
	t        *testing.T
	api      *apitest.Server
	vars     map[string]string
	terminal bool
	in       io.Reader
	out, err buffer
}

func newShell(t *testing.T) *shell {
	t.Helper()
	api, err := apitest.NewServer()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	t.Cleanup(func() {
		if broken := api.Broken(); len(broken) > 0 {
			t.Errorf("requests broke the API's spec: %v", broken)
		}
		if live := api.Live(); live > 0 {
			t.Errorf("%d conversations were left live", live)
		}
	})
	return &shell{t: t, api: api, in: strings.NewReader(""), vars: map[string]string{
		"SPARKLE_API_KEY": apitest.Key, "SPARKLE_BASE_URL": server.URL + "/public/v1", "SPARKLE_CONFIG_DIR": t.TempDir(),
	}}
}

func (s *shell) run(ctx context.Context, args ...string) int {
	s.out.Reset()
	s.err.Reset()
	code := Run(ctx, Env{
		In: s.in, Out: &s.out, Err: &s.err, OutTerminal: s.terminal,
		Getenv:      func(name string) string { return s.vars[name] },
		OpenBrowser: func(context.Context, string) error { return errors.New("no browser in tests") },
	}, args)
	s.t.Logf("sparkle %s: exit %d\n%s%s", strings.Join(args, " "), code, s.out.String(), s.err.String())
	return code
}

// objects are the JSON lines printed.
func (s *shell) objects() []map[string]any {
	s.t.Helper()
	var objects []map[string]any
	for line := range strings.Lines(s.out.String()) {
		var object map[string]any
		if err := json.Unmarshal([]byte(line), &object); err != nil {
			s.t.Fatalf("not a JSON object: %s", line)
		}
		objects = append(objects, object)
	}
	return objects
}

func types(objects []map[string]any) string {
	var types []string
	for _, object := range objects {
		types = append(types, object["type"].(string))
	}
	return strings.Join(types, " ")
}

func (s *shell) file(name, content string) string {
	s.t.Helper()
	path := filepath.Join(s.t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		s.t.Fatal(err)
	}
	return path
}

const renewal = `[0:10] Sam: Okay, let's go with the two-year term.
[0:13] Dana: Great.
[0:14] Dana: I'll get the SSO fix out by Friday.
`

func TestPlayPiped(t *testing.T) {
	s := newShell(t)
	s.api.DropStream = true

	if code := s.run(t.Context(), "play", s.file("call.txt", renewal), "--speed", "10"); code != 0 {
		t.Fatalf("exit %d", code)
	}

	got := s.objects()
	kinds := map[string]int{}
	for _, object := range got {
		kinds[object["type"].(string)]++
	}
	if types(got[:1]) != "cli.conversation" || types(got[len(got)-1:]) != "conversation.ended" ||
		kinds["cli.turn"] != 3 || kinds["moment.detected"] != 2 {
		t.Errorf("printed %s", types(got))
	}
	if n := strings.Count(strings.Join(s.api.Requests(), "\n"), "/stream"); n != 2 {
		t.Errorf("the dropped stream was opened %d times", n)
	}
}

func TestPlayOnATerminalForwardsSignedEvents(t *testing.T) {
	s := newShell(t)
	s.terminal = true
	s.vars["NO_COLOR"] = "1"
	s.vars["SPARKLE_WEBHOOK_SECRET"] = "whsec_mine"
	var mu sync.Mutex
	var received []sparkle.EventType
	handler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		event, err := sparkle.VerifyWebhook(r, "whsec_mine")
		if err != nil || r.Header.Get("Sparkle-Event") != string(event.Type) {
			t.Errorf("got %v with %v", err, r.Header)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		received = append(received, event.Type)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer handler.Close()
	hostile := strings.Replace(renewal, "Great", "\x1b]0;owned\x07Great", 1)

	code := s.run(t.Context(), "play", s.file("call.txt", hostile), "--speed", "20",
		"--forward-to", strings.TrimPrefix(handler.URL, "http://")+"/hook")

	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{
		"00:10  Sam      Okay, let's go with the two-year term.\n", "00:13  Dana     ]0;ownedGreat.\n",
		"◆ decision           Sam: Okay, let's go", "→ moment.detected  204",
	} {
		if !strings.Contains(s.out.String(), want) {
			t.Errorf("printed no %q", want)
		}
	}
	if strings.Contains(s.out.String(), "\x1b") {
		t.Error("printed an escape sequence from the transcript")
	}
	want := []sparkle.EventType{"moment.detected", "moment.detected", "conversation.ended"}
	if !slices.Equal(received, want) {
		t.Errorf("forwarded %v, want %v", received, want)
	}
}

func TestPlayInterrupted(t *testing.T) {
	s := newShell(t)
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(1500*time.Millisecond, cancel)
	long := "[0:00] Sam: I'll go.\n[20:00] Dana: I'll tell the team.\n"

	code := s.run(ctx, "play", s.file("call.txt", long))

	if code != exitInterrupted {
		t.Errorf("exit %d", code)
	}
	if got := types(s.objects()); got != "cli.conversation cli.turn moment.detected conversation.ended" &&
		got != "cli.conversation cli.turn conversation.ended" {
		t.Errorf("printed %s", got)
	}
	if !strings.Contains(s.err.String(), "uses 21 minutes of your monthly test minutes at any speed") {
		t.Errorf("said %s", s.err.String())
	}
}

func TestPlayEndsTheConversationWhenItCannotGoOn(t *testing.T) {
	s := newShell(t)
	// Over the API's 255 characters, which the stand-in refuses as the API would.
	bad := `[{"id":"` + strings.Repeat("x", 300) + `","speaker":"sam","text":"Hello.","start":0,"end":0.1}]`
	code := s.run(t.Context(), "play", s.file("call.json", bad))
	if code != exitFailure || len(s.api.Broken()) != 1 {
		t.Errorf("exit %d, broken %v", code, s.api.Broken())
	}
	if !slices.Contains(s.api.Requests(), "POST /conversations/cnv_1/end") {
		t.Errorf("sent %v", s.api.Requests())
	}
	s.api.ForgetBroken()
}

func TestChatPiped(t *testing.T) {
	s := newShell(t)
	s.in = strings.NewReader("Hello.\nDana: I'll send the notes tonight.\nAnd the deck.\nSam:\nThanks")

	if code := s.run(t.Context(), "chat", "--as", "Sam"); code != 0 {
		t.Fatalf("exit %d", code)
	}

	var said []string
	for _, object := range s.objects() {
		if turn, ok := object["turn"].(map[string]any); ok {
			said = append(said, turn["name"].(string)+": "+turn["text"].(string))
		}
	}
	want := []string{"Sam: Hello.", "Dana: I'll send the notes tonight.", "Dana: And the deck.", "Sam: Thanks"}
	if !slices.Equal(said, want) || len(s.api.Texts()) != 4 {
		t.Errorf("said %q, want %q", said, want)
	}
}

func TestImport(t *testing.T) {
	s := newShell(t)
	s.in = strings.NewReader("WEBVTT\n\n00:01.000 --> 00:03.000\nSam: Let's go with the two-year term.\n")

	if code := s.run(t.Context(), "import", "-"); code != 0 {
		t.Fatalf("exit %d", code)
	}

	if got := types(s.objects()); got != "cli.conversation moment.detected conversation.ended" {
		t.Errorf("printed %s", got)
	}
}

func TestTriggerIsOffline(t *testing.T) {
	s := newShell(t)
	s.vars = map[string]string{"SPARKLE_CONFIG_DIR": t.TempDir()}
	if code := s.run(t.Context(), "secret"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	secret := strings.TrimSpace(s.out.String())
	status := http.StatusOK
	handler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := sparkle.VerifyWebhook(r, secret); err != nil {
			t.Error(err)
		}
		w.WriteHeader(status)
	}))
	defer handler.Close()

	if code := s.run(t.Context(), "trigger", "conversation.ended", "--forward-to", handler.URL); code != 0 {
		t.Errorf("exit %d", code)
	}
	status = http.StatusInternalServerError
	if code := s.run(t.Context(), "trigger", "webhook.ping", "--forward-to", handler.URL); code != exitFailure {
		t.Errorf("a 500 exits %d", code)
	}
	if code := s.run(t.Context(), "trigger", "webhook.ping"); code != exitUsage {
		t.Errorf("without a URL exits %d", code)
	}
	if got := s.api.Requests(); len(got) != 0 {
		t.Errorf("it called the API: %v", got)
	}
}

func TestMomentsTest(t *testing.T) {
	const definition = "name: pricing_objection\nwhen: The customer pushes back on price.\nexamples:\n  skip: ['What does it cost?']\ntests:\n"
	const passing = definition + `  - turns:
      - {speaker: Priya, text: "Is that per seat?"}
      - {speaker: Priya, text: "That's over our budget.", fire: true}
  - name: nothing to find
    turns:
      - {speaker: Tom, text: "Hello."}
`
	const failing = definition + `  - name: counter-offer
    turns:
      - {speaker: Priya, text: "Could you do eight a seat?", fire: true}
      - {speaker: Tom, text: "What's your budget?"}
`
	t.Run("passes, waiting out the rate limit", func(t *testing.T) {
		s := newShell(t)
		s.api.RefuseEvaluations = 1
		if code := s.run(t.Context(), "moments", "test", s.file("a.yaml", passing)); code != 0 {
			t.Errorf("exit %d", code)
		}
		if got := s.objects(); len(got) != 2 || got[0]["passed"] != true || got[1]["test"] != "nothing to find" {
			t.Errorf("printed %v", got)
		}
		if !strings.Contains(s.err.String(), "Waiting 1s") {
			t.Errorf("said %s", s.err.String())
		}
	})

	t.Run("fails on a miss and a false fire", func(t *testing.T) {
		s := newShell(t)
		s.terminal = true
		s.vars["NO_COLOR"] = "1"
		if code := s.run(t.Context(), "moments", "test", s.file("a.yaml", failing)); code != exitFailure {
			t.Errorf("exit %d", code)
		}
		want := `FAIL  pricing_objection, counter-offer: 0 of 1 caught, 1 false
      missed  t1  "Could you do eight a seat?"  scored 0.52, needs 0.60
      false   t2  "What's your budget?"
      try     Name a counter-offer in when.
`
		if s.out.String() != want {
			t.Errorf("printed\n%s\nwant\n%s", s.out.String(), want)
		}
	})

	t.Run("refuses a typo before it evaluates anything", func(t *testing.T) {
		s := newShell(t)
		typo := strings.Replace(passing, "when:", "wen:", 1)
		if code := s.run(t.Context(), "moments", "test", s.file("a.yaml", passing), s.file("b.yaml", typo)); code != exitFailure {
			t.Errorf("exit %d", code)
		}
		if len(s.api.Requests()) != 0 || !strings.Contains(s.err.String(), "line 2: field wen not found") {
			t.Errorf("sent %v and said %s", s.api.Requests(), s.err.String())
		}
	})
}

func TestKeys(t *testing.T) {
	s := newShell(t)
	delete(s.vars, "SPARKLE_API_KEY")

	if code := s.run(t.Context(), "whoami"); code != exitFailure || !strings.Contains(s.err.String(), "Run `sparkle login` and paste it.") {
		t.Errorf("without a key: exit %d, said %s", code, s.err.String())
	}

	stdin := []string{"login", "--api-key-stdin"}
	steps := []struct {
		name, in, env string
		args          []string
		code          int
		says          string
	}{
		{"log in without a terminal", "", "", []string{"login"}, exitUsage, "Pipe it in with --api-key-stdin"},
		{"log in without a key", "", "", stdin, exitUsage, "standard input is empty"},
		{"log in with something else", "hunter2\n", "", stdin, exitFailure, "isn't an API key"},
		{"log in with a live key", "spk_live_x\n", "", stdin, exitFailure, "Add --live"},
		{"log in with a refused key", "spk_test_revoked\n", "", stdin, exitFailure, "The API key is invalid."},
		{"diagnose no key", "", "", []string{"doctor"}, exitFailure, `"ok":false`},
		{"log in", apitest.Key + "\n", "", stdin, 0, `"organization_id":"org_mock"`},
		{"use the saved key", "", "", []string{"whoami"}, 0, "credentials.json"},
		{"diagnose", "", "", []string{"doctor"}, 0, `"ok":true`},
		{"diagnose a refused key", "", "spk_test_revoked", []string{"doctor"}, exitFailure, "The API key is invalid."},
		{"ask for the live key", "", "", []string{"whoami", "--live"}, exitFailure, "no live API key yet"},
		{"prefer the variable", "", "spk_test_revoked", []string{"whoami"}, exitFailure, "The API key is invalid."},
		{"refuse a live variable", "", "spk_live_x", []string{"whoami"}, exitFailure, "Add --live"},
		{"refuse a test key as live", "", apitest.Key, []string{"whoami", "--live"}, exitFailure, "--live needs a live key"},
		{"log out", "", "", []string{"logout"}, 0, `{"forgot":["test"]}`},
		{"be logged out", "", "", []string{"whoami"}, exitFailure, "no test API key yet"},
	}
	for _, step := range steps {
		s.in = strings.NewReader(step.in)
		s.vars["SPARKLE_API_KEY"] = step.env
		code := s.run(t.Context(), step.args...)
		said := s.out.String() + s.err.String()
		if code != step.code || !strings.Contains(said, step.says) {
			t.Errorf("%s: exit %d, want %d and %q", step.name, code, step.code, step.says)
		}
		for _, secret := range []string{apitest.Key, "spk_live_x", "spk_test_revoked", "hunter2"} {
			if strings.Contains(said, secret) {
				t.Errorf("%s: printed the key", step.name)
			}
		}
	}
}

// background runs a command until the function it returns is called, which returns its exit code.
func (s *shell) background(args ...string) (stop func() int) {
	ctx, cancel := context.WithCancel(s.t.Context())
	code := make(chan int, 1)
	go func() { code <- s.run(ctx, args...) }()
	return func() int {
		cancel()
		select {
		case c := <-code:
			return c
		case <-time.After(5 * time.Second):
			s.t.Fatal("it didn't stop")
			return 0
		}
	}
}

func (s *shell) waitFor(what string, done func() bool) {
	s.t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !done(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			s.t.Fatalf("no %s in\n%s%s", what, s.out.String(), s.err.String())
		}
	}
}

func TestListen(t *testing.T) {
	s := newShell(t)
	s.api.DropStream, s.api.ResetStream, s.api.RefuseListeners = true, true, 1
	var mu sync.Mutex
	var received []string
	handler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		received = append(received, strings.TrimSpace(string(body)))
		// The first one fails, which must not stop the rest.
		if len(received) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer handler.Close()
	stop := s.background("listen", "--forward-to", handler.URL)
	s.waitFor("start", func() bool { return strings.Contains(s.err.String(), "Forwarding test events to") })

	other := newShell(t)
	other.api, other.vars = s.api, s.vars
	other.in = strings.NewReader("WEBVTT\n\n00:01.000 --> 00:03.000\nSam: Let's go with the two-year term.\n")
	if code := other.run(t.Context(), "import", "-"); code != 0 {
		t.Fatalf("import: exit %d", code)
	}
	s.waitFor("last forward", func() bool { return strings.Count(s.out.String(), "cli.forward") == 3 })
	if code := stop(); code != 0 {
		t.Errorf("Ctrl-C exits %d", code)
	}

	var events []string
	statuses := map[float64]int{}
	for _, object := range s.objects() {
		if object["type"] == "cli.forward" {
			statuses[object["status"].(float64)]++
		} else {
			events = append(events, object["type"].(string))
		}
	}
	if want := []string{"conversation.created", "stream.reset", "moment.detected", "conversation.ended"}; !slices.Equal(events, want) {
		t.Errorf("printed %v, want %v", events, want)
	}
	if statuses[500] != 1 || statuses[200] != 2 {
		t.Errorf("forwarded with %v", statuses)
	}
	// Byte for byte, in order, and without the reset.
	for i, body := range received {
		if !strings.Contains(s.out.String(), body+"\n") || !strings.Contains(body, events[[]int{0, 2, 3}[i]]) {
			t.Errorf("forwarded %s", body)
		}
	}
	call := `"conversation":{"metadata":{},"title":"Standard input","url":"https://app.sparkle.ai/conversations/cnv_1"}`
	if len(received) != 3 || !strings.Contains(received[1], call) {
		t.Errorf("forwarded %v, with no %s in the moment", received, call)
	}
	for _, want := range []string{"Too many listeners: the organization already has 25", "Some events were missed"} {
		if !strings.Contains(s.err.String(), want) {
			t.Errorf("said no %q in %s", want, s.err.String())
		}
	}
}

func TestListenStopsWhenTheKeyIsRefused(t *testing.T) {
	s := newShell(t)
	s.vars["SPARKLE_API_KEY"] = "spk_test_revoked"
	if code := s.run(t.Context(), "listen"); code != exitFailure || !strings.Contains(s.err.String(), "may have been revoked") {
		t.Errorf("exit %d", code)
	}
}

func TestListenRefusesLiveKeys(t *testing.T) {
	s := newShell(t)
	for _, args := range [][]string{{"listen", "--live"}, {"--live", "listen"}, {"listen"}} {
		code := s.run(t.Context(), args...)
		if code != exitFailure || !strings.Contains(s.err.String(), "Use a test key here, and webhooks for live events") {
			t.Errorf("%v: exit %d", args, code)
		}
		// The last run has no flag, only the key.
		s.vars["SPARKLE_API_KEY"] = "spk_live_x"
	}
	if got := s.api.Requests(); len(got) != 0 {
		t.Errorf("it called the API: %v", got)
	}
}
