package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// ImageHealthcheck is the HEALTHCHECK instruction of an image. Zero values
// mean the image does not say.
type ImageHealthcheck struct {
	Test          []string
	Interval      time.Duration
	Timeout       time.Duration
	StartPeriod   time.Duration
	StartInterval time.Duration
	Retries       int
}

// maxImageDocument bounds the JSON documents read from the image store.
const maxImageDocument = 8 << 20

// ImageHealthcheck returns the healthcheck an image defines for a platform
// ("linux/arm64"; empty means this Mac's), or nil when it has none.
//
// HEALTHCHECK is Docker's addition to the OCI image format, and `container
// image inspect` leaves it out, so it is read from the image's configuration
// in the runtime's content store. A store laid out differently counts as an
// image without a healthcheck.
func (e *Engine) ImageHealthcheck(ctx context.Context, ref, platform string) (*ImageHealthcheck, error) {
	img, err := e.InspectImage(ctx, ref)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var status struct {
		Paths struct {
			AppRoot string `json:"appRoot"`
		} `json:"paths"`
	}
	if err := e.JSON(ctx, &status, "system", "status", "--format", "json"); err != nil || status.Paths.AppRoot == "" {
		return nil, nil
	}
	blobs := filepath.Join(status.Paths.AppRoot, "content", "blobs", "sha256")
	type descriptor struct {
		Digest   string `json:"digest"`
		Platform *struct {
			Platform
			Variant string `json:"variant"`
		} `json:"platform"`
	}
	var doc struct {
		Manifests []descriptor `json:"manifests"`
		Config    descriptor   `json:"config"`
	}
	if !readBlob(blobs, img.Configuration.Descriptor.Digest, &doc) {
		return nil, nil
	}
	if platform == "" {
		platform = "linux/" + runtime.GOARCH
	}
	want := strings.Split(platform, "/")
	for _, m := range doc.Manifests {
		if p := m.Platform; p == nil || len(want) < 2 || p.OS != want[0] || p.Architecture != want[1] {
			continue
		}
		if len(want) > 2 && m.Platform.Variant != "" && m.Platform.Variant != want[2] {
			continue
		}
		if !readBlob(blobs, m.Digest, &doc) {
			return nil, nil
		}
		break
	}
	var config struct {
		Config struct {
			Healthcheck *ImageHealthcheck `json:"Healthcheck"`
		} `json:"config"`
	}
	if !readBlob(blobs, doc.Config.Digest, &config) {
		return nil, nil
	}
	return config.Config.Healthcheck, nil
}

// readBlob decodes one document of the content store, reporting success.
func readBlob(dir, digest string, v any) bool {
	hash, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || !fs.ValidPath(hash) || strings.Contains(hash, "/") {
		return false
	}
	path := filepath.Join(dir, hash)
	if st, err := os.Stat(path); err != nil || st.Size() > maxImageDocument {
		return false
	}
	b, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(b, v) == nil
}
