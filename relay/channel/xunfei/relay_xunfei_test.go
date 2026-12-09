package xunfei

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestXunfeiMakeRequestContextCancellation(t *testing.T) {
	tests := []struct {
		name        string
		cancelLease bool
	}{
		{name: "request context"},
		{name: "lease-linked context", cancelLease: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requestCtx, cancelRequest := context.WithCancel(context.Background())
			leaseCtx, cancelLease := context.WithCancel(context.Background())
			ctx := requestCtx
			cancel := cancelRequest
			var cancelLinked context.CancelFunc
			var stopLeaseCancellation func() bool
			if tt.cancelLease {
				ctx, cancelLinked = context.WithCancel(requestCtx)
				stopLeaseCancellation = context.AfterFunc(leaseCtx, cancelLinked)
				cancel = cancelLease
			}

			requestReceived := make(chan struct{})
			peerErr := make(chan error, 1)
			upgrader := websocket.Upgrader{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					peerErr <- err
					return
				}
				defer conn.Close()

				if _, _, err := conn.ReadMessage(); err != nil {
					peerErr <- err
					return
				}
				close(requestReceived)
				_, _, err = conn.ReadMessage()
				peerErr <- err
			}))
			defer func() {
				cancelRequest()
				cancelLease()
				if cancelLinked != nil {
					cancelLinked()
				}
				if stopLeaseCancellation != nil {
					stopLeaseCancellation()
				}
				server.Close()
			}()

			wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
			dataChan, stopChan, err := xunfeiMakeRequest(ctx, dto.GeneralOpenAIRequest{}, "domain", wsURL, "app-id")
			require.NoError(t, err)
			require.NotNil(t, dataChan)
			require.NotNil(t, stopChan)
			select {
			case <-requestReceived:
			case err := <-peerErr:
				require.NoError(t, err)
			case <-time.After(2 * time.Second):
				t.Fatal("fixture did not receive the websocket request")
			}

			cancel()

			select {
			case err := <-peerErr:
				assert.Error(t, err, "cancellation should close the established websocket")
			case <-time.After(2 * time.Second):
				t.Fatal("websocket stayed open after context cancellation")
			}
			select {
			case _, ok := <-stopChan:
				assert.False(t, ok, "canceled request should exit without a normal stop signal")
			case <-time.After(2 * time.Second):
				t.Fatal("request reader did not exit after cancellation")
			}
		})
	}
}
