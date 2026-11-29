package middleware

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/constant"
	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestZstdRequestBodyHonorsLimit(t *testing.T) {
	previous := constant.MaxRequestBodyMB
	constant.MaxRequestBodyMB = 1
	t.Cleanup(func() { constant.MaxRequestBodyMB = previous })
	enc, err := zstd.NewWriter(nil, zstd.WithWindowSize(1<<17), zstd.WithSingleSegment(false))
	require.NoError(t, err)
	defer enc.Close()
	for _, size := range []int{2048, 1 << 20, (1 << 20) + 1} {
		payload := bytes.Repeat([]byte("x"), size)
		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(enc.EncodeAll(payload, nil)))
		req.Header.Set("Content-Encoding", "zstd")
		router := gin.New()
		wantStatus := http.StatusNoContent
		if size > 1<<20 {
			wantStatus = http.StatusRequestEntityTooLarge
		}
		router.POST("/", DecompressRequestMiddleware(), func(c *gin.Context) {
			defer c.Request.Body.Close()
			assert.Empty(t, c.GetHeader("Content-Encoding"))
			got, err := io.ReadAll(c.Request.Body)
			if size > 1<<20 {
				require.Error(t, err)
				c.Status(http.StatusRequestEntityTooLarge)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, payload, got)
			c.Status(http.StatusNoContent)
		})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		assert.Equal(t, wantStatus, rec.Code)
	}
}
