package stripe_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/provider/stripe"
)

// dialer is Go's own HTTP transport, with connections that the test makes.
func dialer(t *testing.T, dial func() (net.Conn, error)) *stripe.Provider {
	t.Helper()
	transport := &http.Transport{DialTLSContext: func(context.Context, string, string) (net.Conn, error) { return dial() }}
	t.Cleanup(transport.CloseIdleConnections)
	p, err := stripe.New(config(transport))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

var errRefused = &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("private: connection refused")}

// Without a connection nothing can have been created, so the operation may be repeated at
// any later time.
func TestErrors_NotSent(t *testing.T) {
	p := dialer(t, func() (net.Conn, error) { return nil, errRefused })
	_, err := p.CreateCustomer(ctx, billing.CustomerRequest{Operation: operation})
	wantKind(t, err, billing.ProviderUnavailable)
	_, err = p.CreateCheckout(ctx, checkoutRequest())
	wantKind(t, err, billing.ProviderUnavailable)
}

// Go repeats a request by itself if an old connection breaks. The first one may have arrived,
// even if the error is that of the second connection.
func TestErrors_SentOnAConnectionThatBroke(t *testing.T) {
	connections, posts := 0, 0
	p := dialer(t, func() (net.Conn, error) {
		if connections++; connections > 1 {
			return nil, errRefused
		}
		client, server := net.Pipe()
		go func() {
			defer func() { _ = server.Close() }()
			reader := bufio.NewReader(server)
			for {
				r, err := http.ReadRequest(reader)
				if err != nil {
					return
				}
				_, _ = io.Copy(io.Discard, r.Body)
				if r.Method == http.MethodPost {
					posts++
					return
				}
				const body = `{"id": "cs_1", "object": "checkout.session"}`
				_, _ = io.WriteString(server, "HTTP/1.1 404 Not Found\r\nContent-Type: application/json\r\nContent-Length: 44\r\n\r\n"+body)
			}
		}()
		return client, nil
	})
	_, _ = p.Checkout(ctx, "cs_1") // leaves the connection open
	_, err := p.CreateCustomer(ctx, billing.CustomerRequest{Operation: operation})
	wantKind(t, err, billing.ProviderAmbiguous)
	if connections != 2 || posts != 1 {
		t.Errorf("%d connections and %d requests to create, want 2 and 1", connections, posts)
	}
}
