// Command serve runs the web UI against the in-memory fake admin API. It is a
// development and review tool (screenshots, manual checks), never a product.
package main

import (
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/NoobforAl/alert-relay/internal/httpapi/web/webtest"
)

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8099", "listen address")
	wa := flag.Bool("whatsapp", true, "enable the WhatsApp pages")
	seed := flag.Bool("seed", false, "start with demo data")
	bulk := flag.Int("bulk", 0, "with -seed, add this many more messages (for paging)")
	untrusted := flag.Bool("untrusted-names", false, "add contacts whose names are HTML")
	flag.Parse()

	s := webtest.New(webtest.Options{WhatsAppEnabled: *wa, PublicURL: "http://" + *addr, UntrustedNames: *untrusted})
	if *seed {
		s.Seed()
		s.SeedBulk(*bulk)
	}
	h, err := s.Handler()
	if err != nil {
		fail(err)
	}
	srv := &http.Server{Addr: *addr, Handler: h, ReadHeaderTimeout: 5 * time.Second}
	fmt.Fprintf(os.Stderr, "fake admin on http://%s  (login %s / %s)\n", *addr, webtest.Username, webtest.Password)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fail(err)
	}
}
