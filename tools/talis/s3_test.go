package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/require"
)

// newTestS3Client returns a client for an in-memory bucket that holds keys,
// each with the content "data".
func newTestS3Client(t *testing.T, keys ...string) *s3.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("list-type") {
			var contents strings.Builder
			for _, key := range keys {
				fmt.Fprintf(&contents, "<Contents><Key>%s</Key><Size>4</Size></Contents>", key)
			}
			fmt.Fprintf(w, "<ListBucketResult><IsTruncated>false</IsTruncated>%s</ListBucketResult>", contents.String())
			return
		}
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader("data"))
	}))
	t.Cleanup(srv.Close)
	return s3.New(s3.Options{
		Region:       "us-east-1",
		BaseEndpoint: aws.String(srv.URL),
		UsePathStyle: true,
		Credentials:  credentials.NewStaticCredentialsProvider("id", "secret", ""),
	})
}

// TestDownloadS3Directory verifies that objects are written only inside the
// destination directory.
func TestDownloadS3Directory(t *testing.T) {
	t.Run("nested keys", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "out")
		client := newTestS3Client(t, "chain/", "chain/a.jsonl", "chain/val-0/traces/b.jsonl")
		require.NoError(t, downloadS3Directory(t.Context(), client, "bucket", "chain/", dest))
		for _, name := range []string{"a.jsonl", "val-0/traces/b.jsonl"} {
			got, err := os.ReadFile(filepath.Join(dest, name))
			require.NoError(t, err)
			require.Equal(t, "data", string(got))
		}
	})

	for _, key := range []string{"chain/../outside", "chain/x/../../outside", "chain/link/outside"} {
		t.Run(key, func(t *testing.T) {
			parent := t.TempDir()
			dest := filepath.Join(parent, "out")
			require.NoError(t, os.Mkdir(dest, 0o755))
			require.NoError(t, os.Symlink(parent, filepath.Join(dest, "link")))
			client := newTestS3Client(t, key)
			require.Error(t, downloadS3Directory(t.Context(), client, "bucket", "chain/", dest))
			require.NoFileExists(t, filepath.Join(parent, "outside"))
		})
	}
}

// TestSecretFilesArePrivate verifies that files with cloud credentials are
// readable only by their owner, also when they replace an existing file.
func TestSecretFilesArePrivate(t *testing.T) {
	requirePrivate := func(path string) {
		t.Helper()
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.json"), nil, 0o755))
	require.NoError(t, NewConfig("exp", "chain", "").Save(dir))
	requirePrivate(filepath.Join(dir, "config.json"))

	payload := filepath.Join(dir, "payload")
	require.NoError(t, os.Mkdir(payload, 0o755))
	vars := filepath.Join(payload, "vars.sh")
	require.NoError(t, os.WriteFile(vars, []byte("export A=1\n"), 0o755))
	require.NoError(t, writeAWSEnv(vars, Config{}))
	requirePrivate(vars)

	archive := filepath.Join(dir, "payload.tar.gz")
	require.NoError(t, os.WriteFile(archive, nil, 0o644))
	out, err := tarCommand(archive, dir, "payload").CombinedOutput()
	require.NoError(t, err, string(out))
	requirePrivate(archive)
	out, err = tarCommand(filepath.Join(dir, "missing.tar.gz"), dir, "missing").CombinedOutput()
	require.Error(t, err, string(out))
}

func TestCopyFileSetsModeOfExistingFile(t *testing.T) {
	dir := t.TempDir()
	src, dest := filepath.Join(dir, "src"), filepath.Join(dir, "dest")
	require.NoError(t, os.WriteFile(src, []byte("new"), 0o600))
	require.NoError(t, os.WriteFile(dest, []byte("old"), 0o755))

	require.NoError(t, copyFile(src, dest, 0o600))

	info, err := os.Stat(dest)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	got, err := os.ReadFile(dest)
	require.NoError(t, err)
	require.Equal(t, "new", string(got))
}

func TestCopyFileKeepsNarrowerMode(t *testing.T) {
	dir := t.TempDir()
	src, dest := filepath.Join(dir, "src"), filepath.Join(dir, "dest")
	require.NoError(t, os.WriteFile(src, []byte("new"), 0o600))
	require.NoError(t, os.WriteFile(dest, []byte("old"), 0o600))

	require.NoError(t, copyFile(src, dest, 0o755))

	info, err := os.Stat(dest)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}
