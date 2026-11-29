package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestTOMLOnly(t *testing.T) {
	for _, tc := range []struct{ ext, content string }{
		{".toml", `value = "toml"`}, {".conf", `value = "toml"`}, {".config", `value = "toml"`},
	} {
		c := New()
		mustNoError(t, c.Register("value", ""))
		path := filepath.Join(t.TempDir(), "config"+tc.ext)
		writeTestFile(t, path, []byte(tc.content), 0600)
		mustNoError(t, c.LoadFile(path))
	}
	for _, tc := range []struct{ ext, content string }{
		{".json", `{"value":"json"}`}, {".yaml", "value: yaml"}, {".conf", `{"value":"json"}`},
	} {
		c := New()
		mustNoError(t, c.Register("value", ""))
		path := filepath.Join(t.TempDir(), "config"+tc.ext)
		writeTestFile(t, path, []byte(tc.content), 0600)
		if err := c.LoadFile(path); err == nil {
			t.Fatalf("expected an error")
		}
	}
}

func TestSecurityOptions(t *testing.T) {
	tmpDir := t.TempDir()

	t.Run("PathTraversal", func(t *testing.T) {
		cfg := New()
		cfg.SetSecurityOptions(SecurityOptions{
			PreventPathTraversal: true,
		})

		maliciousPaths := []string{
			"../../../etc/passwd",
			"./../etc/passwd",
			"config/../../../etc/passwd",
			filepath.Join("..", "..", "etc", "passwd"),
		}

		for _, malPath := range maliciousPaths {
			err := cfg.LoadFile(malPath)
			if err == nil {
				t.Errorf("expected an error: %s", fmt.Sprintf("Should reject path: %s", malPath))
			}
			checkErrorContains(t, err, "path traversal")
		}

		validPath := filepath.Join(tmpDir, "config.toml")
		writeTestFile(t, validPath, []byte(`test = "value"`), 0644)
		cfg.Register("test", "")

		err := cfg.LoadFile(validPath)
		if err != nil {
			t.Errorf("unexpected error: %v: %s", err, "Should accept valid absolute path")
		}
	})

	t.Run("FileSizeLimit", func(t *testing.T) {
		cfg := New()
		cfg.SetSecurityOptions(SecurityOptions{
			MaxFileSize: 100, // 100 bytes limit
		})

		largePath := filepath.Join(tmpDir, "large.toml")
		largeContent := make([]byte, 1024)
		for i := range largeContent {
			largeContent[i] = 'a'
		}
		writeTestFile(t, largePath, largeContent, 0644)

		err := cfg.LoadFile(largePath)
		checkErrorContains(t, err, "exceeds maximum size")

		sparse := filepath.Join(tmpDir, "sparse.toml")
		writeTestFile(t, sparse, nil, 0644)
		mustNoError(t, os.Truncate(sparse, DefaultMaxFileSize+1))
		checkErrorContains(t, New().LoadFile(sparse), "exceeds maximum size")
	})

	t.Run("FileOwnership", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Skipping ownership test on Windows")
		}

		cfg := New()
		cfg.SetSecurityOptions(SecurityOptions{
			EnforceFileOwnership: true,
		})

		ownedPath := filepath.Join(tmpDir, "owned.toml")
		writeTestFile(t, ownedPath, []byte(`test = "value"`), 0644)

		cfg.Register("test", "")
		err := cfg.LoadFile(ownedPath)
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
	})
}
