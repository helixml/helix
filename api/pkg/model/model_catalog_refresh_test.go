package model

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestModelCatalogRefreshRetainsLastGoodSnapshot(t *testing.T) {
	var requests atomic.Int64
	refreshServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch requests.Add(1) {
		case 1:
			fmt.Fprint(w, `{"example":{"models":{"live-model":{"name":"Live model","cost":{"input":4,"output":8}}}}}`)
		case 2:
			fmt.Fprint(w, `{"example":{"models":{}}}`)
		default:
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
		}
	}))
	defer refreshServer.Close()

	p, err := NewBaseModelInfoProvider()
	require.NoError(t, err)
	cachePath := filepath.Join(t.TempDir(), ".models-dev", "catalog.json.gz")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	bundled := &ModelInfoRequest{Provider: "openai", Model: "gpt-4o"}
	live := &ModelInfoRequest{Provider: "example", Model: "live-model"}
	_, err = p.GetModelInfo(ctx, bundled)
	require.NoError(t, err)
	_, err = p.GetModelInfo(ctx, live)
	require.Error(t, err)

	done := make(chan struct{})
	go func() {
		defer close(done)
		p.refreshCatalog(ctx, refreshServer.URL, cachePath, 20*time.Millisecond)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	require.Eventually(t, func() bool { return requests.Load() >= 4 }, 3*time.Second, 10*time.Millisecond)
	info, err := p.GetModelInfo(ctx, live)
	require.NoError(t, err)
	assert.Equal(t, "0.000008", info.Pricing.Completion)
	_, err = p.GetModelInfo(ctx, bundled)
	require.Error(t, err)

	restarted, err := NewBaseModelInfoProvider()
	require.NoError(t, err)
	restarted.loadCachedCatalog(cachePath)
	info, err = restarted.GetModelInfo(ctx, live)
	require.NoError(t, err)
	assert.Equal(t, "0.000008", info.Pricing.Completion)

	require.NoError(t, os.WriteFile(cachePath, []byte("corrupt cache"), 0600))
	offline, err := NewBaseModelInfoProvider()
	require.NoError(t, err)
	offline.loadCachedCatalog(cachePath)
	_, err = offline.GetModelInfo(ctx, bundled)
	require.NoError(t, err)
}
