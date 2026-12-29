//go:build unit

package service

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestForkUpdateAssets(t *testing.T) {
	const base = "https://github.com/Drsakura/sub2api/releases/download/v1.2.3/"
	name := fmt.Sprintf("sub2api_1.2.3_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	archive := Asset{Name: name, DownloadURL: base + name}
	manifest := Asset{Name: "checksums.txt", DownloadURL: base + "checksums.txt"}
	_, err := selectForkAssets("1.2.3", []Asset{archive, manifest})
	require.NoError(t, err)
	for _, invalid := range [][]Asset{
		{archive}, {manifest}, {archive, archive, manifest},
		{{Name: name, DownloadURL: "https://github.com/Wei-Shaw/sub2api/releases/download/v1.2.3/" + name}, manifest},
		{archive, {Name: manifest.Name, DownloadURL: base + "../v1.0.0/checksums.txt"}},
	} {
		_, err = selectForkAssets("1.2.3", invalid)
		require.Error(t, err)
	}
}

type signedReleaseStub struct {
	updateServiceGitHubClientStub
	manifest, sig []byte
}

func (s *signedReleaseStub) FetchChecksumFile(_ context.Context, url string) ([]byte, error) {
	if url == "signature" {
		return s.sig, nil
	}
	return s.manifest, nil
}

func TestForkUpdateSignaturePolicy(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	t.Setenv("UPDATE_ED25519_PUBLIC_KEY", base64.StdEncoding.EncodeToString(pub))
	path := filepath.Join(t.TempDir(), "payload")
	data := []byte("fixture")
	require.NoError(t, os.WriteFile(path, data, 0600))
	client := &signedReleaseStub{manifest: []byte(fmt.Sprintf("%x  payload\n", sha256.Sum256(data)))}
	client.sig = ed25519.Sign(priv, client.manifest)
	svc := NewUpdateService(&updateServiceCacheStub{}, client, "1.2.3", "release")
	check := func(sig string) error {
		return svc.verifyChecksum(context.Background(), path, forkAssets{manifest: "manifest", signature: sig})
	}
	require.NoError(t, check("signature"))
	require.ErrorContains(t, check(""), "missing required")
	require.NoError(t, os.WriteFile(path, []byte("modified"), 0600))
	require.ErrorContains(t, check("signature"), "checksum mismatch")
	client.sig[0] ^= 1
	require.ErrorContains(t, check("signature"), "signature verification failed")
	t.Setenv("UPDATE_ED25519_PUBLIC_KEY", "invalid")
	require.ErrorContains(t, check("signature"), "invalid UPDATE_ED25519_PUBLIC_KEY")
}

func TestForkUpdateIgnoresCachedReleaseWhenUnavailable(t *testing.T) {
	client := &updateServiceGitHubClientStub{release: &GitHubRelease{TagName: "v1.1.0"}}
	svc := NewUpdateService(&updateServiceCacheStub{}, client, "1.0.0", "release")
	info, err := svc.CheckUpdate(context.Background(), true)
	require.NoError(t, err)
	require.True(t, info.HasUpdate)
	for _, tag := range []string{"v1.2.3-beta", "v1.2.3.1", "v2.0", "v01.2.3"} {
		client.release = &GitHubRelease{TagName: tag}
		require.ErrorContains(t, svc.PerformUpdate(context.Background()), "expected a stable")
	}
}
