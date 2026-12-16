package delegatedentities

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/singlestore-labs/singlestore-go/management"
	"github.com/stretchr/testify/require"
)

const testWaitEntity = "arn:aws:iam::123456789012:role/singlestore-s3-ro"

func TestParseImportID(t *testing.T) {
	clusterID := uuid.MustParse("aabbccdd-eeff-1234-5678-90abcdef1234")

	t.Run("splits on first slash preserving role path", func(t *testing.T) {
		roleWithPath := "arn:aws:iam::123456789012:role/service-role/team/singlestore-s3-ro"
		gotID, gotRawID, gotEntity, err := parseImportID(clusterID.String() + "/" + roleWithPath)
		require.Nil(t, err)
		require.Equal(t, clusterID, gotID)
		require.Equal(t, clusterID.String(), gotRawID)
		require.Equal(t, roleWithPath, gotEntity)
	})

	t.Run("preserves uppercase cluster ID formatting", func(t *testing.T) {
		upperID := "AABBCCDD-EEFF-1234-5678-90ABCDEF1234"
		gotID, gotRawID, gotEntity, err := parseImportID(upperID + "/" + testWaitEntity)
		require.Nil(t, err)
		require.Equal(t, clusterID, gotID)
		require.Equal(t, upperID, gotRawID)
		require.Equal(t, testWaitEntity, gotEntity)
	})

	t.Run("rejects missing slash", func(t *testing.T) {
		_, _, _, err := parseImportID(clusterID.String())
		require.NotNil(t, err)
		require.Contains(t, err.Summary, "Invalid import ID")
	})

	t.Run("rejects empty entity", func(t *testing.T) {
		_, _, _, err := parseImportID(clusterID.String() + "/")
		require.NotNil(t, err)
	})

	t.Run("rejects invalid UUID", func(t *testing.T) {
		_, _, _, err := parseImportID("not-a-uuid/arn:aws:iam::123456789012:role/test")
		require.NotNil(t, err)
		require.Contains(t, err.Detail, "not a valid UUID")
	})
}

func TestDelegatedEntityResponseErrorDecisionTable(t *testing.T) {
	clusterID := uuid.MustParse("aabbccdd-eeff-1234-5678-90abcdef1234")
	emptyResult := management.DelegatedEntitiesResult{Entities: []management.DelegatedEntity{}}

	makeResp := func(status int, contentType string, json200 *management.DelegatedEntitiesResult) *management.GetV2ClustersClusterIDDelegatedEntitiesResponse {
		hdr := http.Header{}
		if contentType != "" {
			hdr.Set("Content-Type", contentType)
		}

		return &management.GetV2ClustersClusterIDDelegatedEntitiesResponse{
			HTTPResponse: &http.Response{StatusCode: status, Header: hdr},
			Body:         []byte("body"),
			JSON200:      json200,
		}
	}

	t.Run("401 stops immediately", func(t *testing.T) {
		rerr := delegatedEntityResponseError(clusterID, makeResp(http.StatusUnauthorized, "", nil), newNotFoundTracker())
		require.NotNil(t, rerr)
		require.False(t, rerr.Retryable)
	})

	t.Run("403 stops immediately", func(t *testing.T) {
		rerr := delegatedEntityResponseError(clusterID, makeResp(http.StatusForbidden, "", nil), newNotFoundTracker())
		require.NotNil(t, rerr)
		require.False(t, rerr.Retryable)
	})

	t.Run("409 stops immediately", func(t *testing.T) {
		rerr := delegatedEntityResponseError(clusterID, makeResp(http.StatusConflict, "", nil), newNotFoundTracker())
		require.NotNil(t, rerr)
		require.False(t, rerr.Retryable)
	})

	t.Run("400 stops immediately", func(t *testing.T) {
		rerr := delegatedEntityResponseError(clusterID, makeResp(http.StatusBadRequest, "", nil), newNotFoundTracker())
		require.NotNil(t, rerr)
		require.False(t, rerr.Retryable)
	})

	t.Run("404 retries during grace then stops", func(t *testing.T) {
		now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
		tracker := &notFoundTracker{
			grace: time.Minute,
			now:   func() time.Time { return now },
		}

		rerr := delegatedEntityResponseError(clusterID, makeResp(http.StatusNotFound, "", nil), tracker)
		require.NotNil(t, rerr)
		require.True(t, rerr.Retryable)

		now = now.Add(30 * time.Second)
		rerr = delegatedEntityResponseError(clusterID, makeResp(http.StatusNotFound, "", nil), tracker)
		require.NotNil(t, rerr)
		require.True(t, rerr.Retryable)

		now = now.Add(31 * time.Second)
		rerr = delegatedEntityResponseError(clusterID, makeResp(http.StatusNotFound, "", nil), tracker)
		require.NotNil(t, rerr)
		require.False(t, rerr.Retryable)
	})

	t.Run("5xx and 429 retry", func(t *testing.T) {
		for _, status := range []int{http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable} {
			rerr := delegatedEntityResponseError(clusterID, makeResp(status, "", nil), newNotFoundTracker())
			require.NotNil(t, rerr)
			require.True(t, rerr.Retryable, "status %d should be retryable", status)
		}
	})

	t.Run("200 non-JSON retries", func(t *testing.T) {
		rerr := delegatedEntityResponseError(clusterID, makeResp(http.StatusOK, "text/html", nil), newNotFoundTracker())
		require.NotNil(t, rerr)
		require.True(t, rerr.Retryable)
	})

	t.Run("200 valid JSON returns nil", func(t *testing.T) {
		rerr := delegatedEntityResponseError(clusterID, makeResp(http.StatusOK, "application/json", &emptyResult), newNotFoundTracker())
		require.Nil(t, rerr)
	})
}

func TestWaitForDelegatedEntityEventuallyAppears(t *testing.T) {
	clusterID := uuid.MustParse("aabbccdd-eeff-1234-5678-90abcdef1234")
	entity := testWaitEntity
	var calls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := calls.Add(1)
		w.Header().Add("Content-Type", "application/json")
		if n < 2 {
			_, _ = w.Write([]byte(`{"entities":[]}`))

			return
		}
		_, _ = w.Write([]byte(`{"entities":[{"entity":"arn:aws:iam::123456789012:role/singlestore-s3-ro","createdAt":"2026-11-30T10:00:00Z"}]}`))
	}))
	t.Cleanup(server.Close)

	client, err := management.NewClientWithResponses(server.URL)
	require.NoError(t, err)

	got, werr := waitForDelegatedEntity(t.Context(), client, clusterID, entity, 5*time.Second)
	require.Nil(t, werr)
	require.Equal(t, entity, got.Entity)
	require.GreaterOrEqual(t, calls.Load(), int32(2))
}

func TestWaitForDelegatedEntityStopsImmediatelyOn401(t *testing.T) {
	clusterID := uuid.MustParse("aabbccdd-eeff-1234-5678-90abcdef1234")
	entity := testWaitEntity
	var calls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)

	client, err := management.NewClientWithResponses(server.URL)
	require.NoError(t, err)

	_, werr := waitForDelegatedEntity(t.Context(), client, clusterID, entity, 5*time.Second)
	require.NotNil(t, werr)
	require.Equal(t, int32(1), calls.Load())
}

func TestWaitForDelegatedEntityTimeoutIncludesLastState(t *testing.T) {
	clusterID := uuid.MustParse("aabbccdd-eeff-1234-5678-90abcdef1234")
	entity := testWaitEntity

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"entities":[]}`))
	}))
	t.Cleanup(server.Close)

	client, err := management.NewClientWithResponses(server.URL)
	require.NoError(t, err)

	_, werr := waitForDelegatedEntity(t.Context(), client, clusterID, entity, 300*time.Millisecond)
	require.NotNil(t, werr)
	require.Contains(t, werr.Detail, "did not appear")
	require.Contains(t, werr.Detail, "observed 0 delegated entities")
}

func TestWaitForDelegatedEntityRetriesNetworkError(t *testing.T) {
	clusterID := uuid.MustParse("aabbccdd-eeff-1234-5678-90abcdef1234")
	entity := testWaitEntity
	var calls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			hj, ok := w.(http.Hijacker)
			require.True(t, ok)
			conn, _, err := hj.Hijack()
			require.NoError(t, err)
			_ = conn.Close()

			return
		}
		w.Header().Add("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"entities":[{"entity":"arn:aws:iam::123456789012:role/singlestore-s3-ro","createdAt":"2026-11-30T10:00:00Z"}]}`))
	}))
	t.Cleanup(server.Close)

	client, err := management.NewClientWithResponses(server.URL)
	require.NoError(t, err)

	got, werr := waitForDelegatedEntity(t.Context(), client, clusterID, entity, 5*time.Second)
	require.Nil(t, werr)
	require.Equal(t, entity, got.Entity)
	require.GreaterOrEqual(t, calls.Load(), int32(2))
}

func TestWaitForDelegatedEntity404GraceStopsBeforeTimeout(t *testing.T) {
	prev := delegatedEntityNotFoundGrace
	delegatedEntityNotFoundGrace = 600 * time.Millisecond
	t.Cleanup(func() { delegatedEntityNotFoundGrace = prev })

	clusterID := uuid.MustParse("aabbccdd-eeff-1234-5678-90abcdef1234")
	entity := testWaitEntity
	var calls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(server.Close)

	client, err := management.NewClientWithResponses(server.URL)
	require.NoError(t, err)

	start := time.Now()
	_, werr := waitForDelegatedEntity(t.Context(), client, clusterID, entity, time.Hour)
	require.NotNil(t, werr)
	require.Contains(t, werr.Detail, "not found")
	require.GreaterOrEqual(t, calls.Load(), int32(2))
	require.Less(t, time.Since(start), 10*time.Second)
}

func TestReadDelegatedEntitiesTransient404Recovers(t *testing.T) {
	prev := delegatedEntityNotFoundGrace
	delegatedEntityNotFoundGrace = 2 * time.Second
	t.Cleanup(func() { delegatedEntityNotFoundGrace = prev })

	clusterID := uuid.MustParse("aabbccdd-eeff-1234-5678-90abcdef1234")
	var calls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusNotFound)

			return
		}
		w.Header().Add("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"entities":[{"entity":"arn:aws:iam::123456789012:role/singlestore-s3-ro","createdAt":"2026-11-30T10:00:00Z"}]}`))
	}))
	t.Cleanup(server.Close)

	client, err := management.NewClientWithResponses(server.URL)
	require.NoError(t, err)

	resp, notFound, serr := readDelegatedEntities(t.Context(), client, clusterID)
	require.Nil(t, serr)
	require.False(t, notFound)
	require.NotNil(t, resp)
	require.NotNil(t, resp.JSON200)
	require.Len(t, resp.JSON200.Entities, 1)
	require.GreaterOrEqual(t, calls.Load(), int32(2))
}

func TestReadDelegatedEntitiesPersistent404ConfirmsNotFound(t *testing.T) {
	prev := delegatedEntityNotFoundGrace
	delegatedEntityNotFoundGrace = 600 * time.Millisecond
	t.Cleanup(func() { delegatedEntityNotFoundGrace = prev })

	clusterID := uuid.MustParse("aabbccdd-eeff-1234-5678-90abcdef1234")
	var calls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(server.Close)

	client, err := management.NewClientWithResponses(server.URL)
	require.NoError(t, err)

	_, notFound, serr := readDelegatedEntities(t.Context(), client, clusterID)
	require.Nil(t, serr)
	require.True(t, notFound)
	require.GreaterOrEqual(t, calls.Load(), int32(2))
}

func TestReadDelegatedEntities404FollowedByErrorPreservesState(t *testing.T) {
	prev := delegatedEntityNotFoundGrace
	delegatedEntityNotFoundGrace = 2 * time.Second
	t.Cleanup(func() { delegatedEntityNotFoundGrace = prev })

	clusterID := uuid.MustParse("aabbccdd-eeff-1234-5678-90abcdef1234")
	var calls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusNotFound)

			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"message":"upstream failure"}`))
	}))
	t.Cleanup(server.Close)

	client, err := management.NewClientWithResponses(server.URL)
	require.NoError(t, err)

	_, notFound, serr := readDelegatedEntities(t.Context(), client, clusterID)
	require.NotNil(t, serr)
	require.False(t, notFound)
}
