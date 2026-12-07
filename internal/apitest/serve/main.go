// Command serve runs a stand-in for Sparkle's API, to try the CLI offline:
//
//	go run ./internal/apitest/serve
//	SPARKLE_API_KEY=spk_test_mock SPARKLE_BASE_URL=http://127.0.0.1:8099/public/v1 sparkle chat
package main

import (
	"flag"
	"log"
	"net/http"

	"github.com/sparklecomputer/sparkle-cli/internal/apitest"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8099", "address to listen on")
	drop := flag.Bool("drop-stream", false, "cut each event stream's first connection")
	reset := flag.Bool("reset-stream", false, "say events were lost when the organization's stream resumes")
	full := flag.Int("refuse-listeners", 0, "answer this many requests for the organization's stream with a 429 first")
	refuse := flag.Int("refuse-evaluations", 0, "answer this many evaluations with a 429 first")
	flag.Parse()

	server, err := apitest.NewServer()
	if err != nil {
		log.Fatal(err)
	}
	server.DropStream, server.ResetStream, server.RefuseListeners, server.RefuseEvaluations = *drop, *reset, *full, *refuse
	server.Log = func(line string) { log.Println(line) }
	log.Printf("serving http://%s/public/v1 for the key %s", *addr, apitest.Key)
	log.Fatal(http.ListenAndServe(*addr, server))
}
