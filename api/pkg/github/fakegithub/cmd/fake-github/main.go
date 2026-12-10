// Command fake-github serves a fakegithub.Server for manual end-to-end tests
// against a running Helix stack.
//
//	go run ./pkg/github/fakegithub/cmd/fake-github -listen :8765 -root /tmp/fake-github -token secret
//
// Create a repository with
//
//	curl -X POST -H 'Authorization: Bearer secret' localhost:8765/api/v3/orgs/acme/repos -d '{"name":"widgets"}'
//
// and read back its default branch and the order branches arrived with
// GET /api/v3/repos/acme/widgets and GET /api/v3/repos/acme/widgets/received-refs.
package main

import (
	"flag"
	"log"
	"net/http"
	"os"

	"github.com/helixml/helix/api/pkg/github/fakegithub"
)

func main() {
	listen := flag.String("listen", ":8765", "address to listen on")
	root := flag.String("root", "", "directory for the bare repositories (required)")
	token := flag.String("token", "", "the only credential accepted; empty accepts any request")
	baseURL := flag.String("base-url", "", "origin used in clone_url and html_url; defaults to the request's host")
	tlsCert := flag.String("tls-cert", "", "serve HTTPS with this certificate (and -tls-key)")
	tlsKey := flag.String("tls-key", "", "key for -tls-cert")
	flag.Parse()
	if *root == "" {
		log.Fatal("-root is required")
	}
	if err := os.MkdirAll(*root, 0o755); err != nil {
		log.Fatal(err)
	}
	srv, err := fakegithub.New(*root, *token)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("fake GitHub on %s, repositories in %s", *listen, *root)
	if *tlsCert != "" {
		log.Fatal(http.ListenAndServeTLS(*listen, *tlsCert, *tlsKey, srv.Handler(*baseURL)))
	}
	log.Fatal(http.ListenAndServe(*listen, srv.Handler(*baseURL)))
}
