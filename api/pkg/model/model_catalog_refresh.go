package model

import (
	"compress/gzip"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

const (
	modelsDevURL         = "https://models.dev/api.json?type=all"
	maxModelCatalogBytes = 32 << 20
	modelCatalogInterval = time.Hour
)

//go:embed models_dev.json.gz
var bundledModelCatalog string

func NewBaseModelInfoProvider() (*BaseModelInfoProvider, error) {
	catalog, err := readModelCatalog(strings.NewReader(bundledModelCatalog))
	if err != nil {
		return nil, fmt.Errorf("read bundled model catalogue: %w", err)
	}
	p := &BaseModelInfoProvider{}
	p.catalog.Store(catalog)
	return p, nil
}

// StartRefresh restores the last successful refresh and keeps the catalogue
// current for the lifetime of ctx.
func (p *BaseModelInfoProvider) StartRefresh(ctx context.Context, cachePath string) {
	p.loadCachedCatalog(cachePath)
	go p.refreshCatalog(ctx, modelsDevURL, cachePath, modelCatalogInterval)
}

func (p *BaseModelInfoProvider) loadCachedCatalog(path string) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		log.Warn().Err(err).Msg("could not open cached model catalogue")
		return
	}
	defer file.Close()

	catalog, err := readModelCatalog(file)
	if err != nil {
		log.Warn().Err(err).Msg("could not read cached model catalogue")
		return
	}
	p.catalog.Store(catalog)
}

func (p *BaseModelInfoProvider) refreshCatalog(ctx context.Context, url, cachePath string, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for ctx.Err() == nil {
		data, catalog, err := fetchModelCatalog(ctx, url)
		if err != nil {
			if ctx.Err() == nil {
				log.Warn().Err(err).Msg("could not refresh models.dev catalogue")
			}
		} else {
			p.catalog.Store(catalog)
			if err := writeModelCatalog(cachePath, data); err != nil {
				log.Warn().Err(err).Msg("could not persist models.dev catalogue")
			} else {
				log.Info().Msg("refreshed and cached models.dev catalogue")
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func fetchModelCatalog(ctx context.Context, url string) ([]byte, *modelCatalog, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("models.dev returned %s", resp.Status)
	}
	data, err := readModelCatalogBytes(resp.Body)
	if err != nil {
		return nil, nil, err
	}
	catalog, err := parseModelsDev(data)
	if err != nil {
		return nil, nil, err
	}
	return data, catalog, nil
}

// DownloadModelCatalog validates and writes a build-time models.dev snapshot.
func DownloadModelCatalog(ctx context.Context, path string) error {
	data, _, err := fetchModelCatalog(ctx, modelsDevURL)
	if err != nil {
		return err
	}
	return writeModelCatalog(path, data)
}

func readModelCatalog(reader io.Reader) (*modelCatalog, error) {
	gz, err := gzip.NewReader(reader)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	data, err := readModelCatalogBytes(gz)
	if err != nil {
		return nil, err
	}
	return parseModelsDev(data)
}

func readModelCatalogBytes(reader io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, maxModelCatalogBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxModelCatalogBytes {
		return nil, fmt.Errorf("model catalogue exceeds %d bytes", maxModelCatalogBytes)
	}
	return data, nil
}

func writeModelCatalog(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".models-dev-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()

	gz := gzip.NewWriter(file)
	if _, err := gz.Write(data); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
