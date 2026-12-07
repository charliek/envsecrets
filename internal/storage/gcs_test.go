package storage

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"cloud.google.com/go/storage"
	"github.com/charliek/envsecrets/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
)

// notFoundGCS returns a GCSStorage pointed at a fake JSON API that answers
// every request with a 404, the way GCS reports a missing object or bucket.
func notFoundGCS(t *testing.T) *GCSStorage {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":404,"message":"Not Found","errors":[{"reason":"notFound","message":"Not Found"}]}}`))
	}))
	t.Cleanup(srv.Close)

	client, err := storage.NewClient(context.Background(),
		option.WithEndpoint(srv.URL+"/storage/v1/"),
		option.WithoutAuthentication(),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	return &GCSStorage{client: client, bucket: "bucket"}
}

// The storage client wraps its not-found sentinels (since v1.5x), so these
// must be matched with errors.Is; a plain == comparison turns "missing" into
// a hard error and breaks the first push to a new repository.
func TestGCSStorage_NotFoundIsNotAnError(t *testing.T) {
	ctx := context.Background()
	s := notFoundGCS(t)

	t.Run("Exists reports false", func(t *testing.T) {
		exists, err := s.Exists(ctx, "owner/repo/HEAD")
		require.NoError(t, err)
		assert.False(t, exists)
	})

	t.Run("BucketExists reports false", func(t *testing.T) {
		exists, err := s.BucketExists(ctx)
		require.NoError(t, err)
		assert.False(t, exists)
	})

	t.Run("Delete of a missing object succeeds", func(t *testing.T) {
		assert.NoError(t, s.Delete(ctx, "owner/repo/HEAD"))
	})

	t.Run("Download maps to ErrFileNotFound", func(t *testing.T) {
		_, err := s.Download(ctx, "owner/repo/HEAD")
		require.Error(t, err)
		assert.ErrorIs(t, err, domain.ErrFileNotFound)
	})
}
