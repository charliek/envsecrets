package storage

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"testing"

	"cloud.google.com/go/storage"
	"github.com/charliek/envsecrets/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
)

func TestValidateGCSCredentials(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    option.CredentialsType
		wantErr string
	}{
		{"service account", `{"type":"service_account"}`, option.ServiceAccount, ""},
		{"authorized user", `{"type":"authorized_user"}`, option.AuthorizedUser, ""},
		{"external account", `{"type":"external_account"}`, option.ExternalAccount, ""},
		{"impersonated", `{"type":"impersonated_service_account"}`, option.ImpersonatedServiceAccount, ""},
		{"unsupported type", `{"type":"gdch_service_account"}`, "", "unsupported credential type"},
		{"missing type", `{"client_email":"x@example.com"}`, "", "missing 'type'"},
		{"non-string type", `{"type":42}`, "", "missing 'type'"},
		{"invalid json", `{not json`, "", "not valid JSON"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := validateGCSCredentials([]byte(tt.input))
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.Empty(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// testServiceAccountJSON builds a syntactically valid service account key
// with a freshly generated RSA key, so the client can parse it offline.
func testServiceAccountJSON(t *testing.T) []byte {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})

	b, err := json.Marshal(map[string]string{
		"type":           "service_account",
		"project_id":     "envsecrets-test",
		"private_key_id": "test-key-id",
		"private_key":    string(keyPEM),
		"client_email":   "envsecrets-test@envsecrets-test.iam.gserviceaccount.com",
		"client_id":      "123456789",
		"token_uri":      "https://oauth2.googleapis.com/token",
	})
	require.NoError(t, err)
	return b
}

func TestNewGCSStorage_Credentials(t *testing.T) {
	ctx := context.Background()

	t.Run("service account credentials build a client", func(t *testing.T) {
		creds := base64.StdEncoding.EncodeToString(testServiceAccountJSON(t))
		s, err := NewGCSStorage(ctx, "bucket", creds)
		require.NoError(t, err)
		require.NotNil(t, s)
		assert.NoError(t, s.Close())
	})

	t.Run("authorized user credentials build a client", func(t *testing.T) {
		b, err := json.Marshal(map[string]string{
			"type":          "authorized_user",
			"client_id":     "id.apps.googleusercontent.com",
			"client_secret": "secret",
			"refresh_token": "refresh",
		})
		require.NoError(t, err)
		s, err := NewGCSStorage(ctx, "bucket", base64.StdEncoding.EncodeToString(b))
		require.NoError(t, err)
		require.NotNil(t, s)
		assert.NoError(t, s.Close())
	})

	t.Run("invalid base64 is rejected", func(t *testing.T) {
		_, err := NewGCSStorage(ctx, "bucket", "!!!not-base64!!!")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to decode credentials")
	})

	t.Run("unsupported type is rejected before the client", func(t *testing.T) {
		creds := base64.StdEncoding.EncodeToString([]byte(`{"type":"gdch_service_account"}`))
		_, err := NewGCSStorage(ctx, "bucket", creds)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unsupported credential type")
	})
}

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
