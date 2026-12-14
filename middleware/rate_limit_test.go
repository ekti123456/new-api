package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func useRateLimitMiniRedis(t *testing.T) (*miniredis.Miniredis, *redis.Client) {
	t.Helper()

	previousRedisEnabled := common.RedisEnabled
	previousRedisClient := common.RDB
	redisServer := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	require.NoError(t, redisClient.Ping(context.Background()).Err())

	common.RedisEnabled = true
	common.RDB = redisClient
	t.Cleanup(func() {
		_ = redisClient.Close()
		common.RedisEnabled = previousRedisEnabled
		common.RDB = previousRedisClient
	})

	return redisServer, redisClient
}

func TestCriticalRateLimitInspectionDoesNotConsumeOrResetWindow(t *testing.T) {
	server, _ := useRateLimitMiniRedis(t)
	previousEnabled := common.CriticalRateLimitEnable.Swap(true)
	previousNum, previousDuration := common.CriticalRateLimitNum, common.CriticalRateLimitDuration
	common.CriticalRateLimitNum, common.CriticalRateLimitDuration = 2, 60
	t.Cleanup(func() {
		common.CriticalRateLimitEnable.Store(previousEnabled)
		common.CriticalRateLimitNum, common.CriticalRateLimitDuration = previousNum, previousDuration
	})
	router := gin.New()
	require.NoError(t, router.SetTrustedProxies(nil))
	router.GET("/login", CriticalRateLimit(), func(c *gin.Context) { c.Status(204) })
	const ip = "203.0.113.80"
	assert.Equal(t, 204, performRateLimitRequest(router, "/login", ip+":1234").Code)
	assert.Equal(t, 204, performRateLimitRequest(router, "/login", ip+":1234").Code)
	server.FastForward(17 * time.Second)
	first, err := GetCriticalRateLimitStatus(context.Background(), "::ffff:"+ip)
	require.NoError(t, err)
	assert.True(t, first.Blocked)
	assert.Equal(t, int64(2), first.Count)
	assert.Equal(t, int64(43), first.RemainingSeconds)
	second, err := GetCriticalRateLimitStatus(context.Background(), ip)
	require.NoError(t, err)
	assert.Equal(t, first, second)
	assert.Equal(t, 429, performRateLimitRequest(router, "/login", ip+":1234").Code)
	common.CriticalRateLimitEnable.Store(false)
	disabled, err := GetCriticalRateLimitStatus(context.Background(), ip)
	require.NoError(t, err)
	assert.False(t, disabled.Enabled)
	assert.False(t, disabled.Blocked)
	assert.Equal(t, 204, performRateLimitRequest(router, "/login", ip+":1234").Code)
	common.CriticalRateLimitEnable.Store(true)
	server.FastForward(43 * time.Second)
	last, err := GetCriticalRateLimitStatus(context.Background(), ip)
	require.NoError(t, err)
	assert.False(t, last.Blocked)
	assert.Zero(t, last.Count)
}

func TestIPRateLimitSwitchesApplyToRegisteredRoutes(t *testing.T) {
	limits := []struct {
		path    string
		enabled *atomic.Bool
		count   *int
		seconds *int64
		handler func() func(*gin.Context)
	}{
		{"/", &common.GlobalWebRateLimitEnable, &common.GlobalWebRateLimitNum, &common.GlobalWebRateLimitDuration, GlobalWebRateLimit},
		{"/api/status", &common.GlobalApiRateLimitEnable, &common.GlobalApiRateLimitNum, &common.GlobalApiRateLimitDuration, GlobalAPIRateLimit},
		{"/api/user/login", &common.CriticalRateLimitEnable, &common.CriticalRateLimitNum, &common.CriticalRateLimitDuration, CriticalRateLimit},
	}
	for _, limit := range limits {
		oldEnabled := limit.enabled.Swap(false)
		oldCount, oldSeconds := *limit.count, *limit.seconds
		*limit.count, *limit.seconds = 1, 60
		t.Cleanup(func() {
			limit.enabled.Store(oldEnabled)
			*limit.count, *limit.seconds = oldCount, oldSeconds
		})
	}
	for _, backend := range []string{"memory", "redis"} {
		t.Run(backend, func(t *testing.T) {
			oldRedis := common.RedisEnabled
			t.Cleanup(func() { common.RedisEnabled = oldRedis })
			common.RedisEnabled = false
			if backend == "redis" {
				useRateLimitMiniRedis(t)
			} else {
				original := inMemoryRateLimiter
				t.Cleanup(func() { inMemoryRateLimiter = original })
				inMemoryRateLimiter = new(common.InMemoryRateLimiter)
				inMemoryRateLimiter.Init(0)
			}
			router := gin.New()
			require.NoError(t, router.SetTrustedProxies(nil))
			for _, limit := range limits {
				router.GET(limit.path, limit.handler(), func(c *gin.Context) { c.Status(http.StatusNoContent) })
			}
			const ip = "203.0.113.156:1234"
			for _, limit := range limits {
				for range 2 {
					assert.Equal(t, 204, performRateLimitRequest(router, limit.path, ip).Code, limit.path)
				}
				limit.enabled.Store(true)
				assert.Equal(t, 204, performRateLimitRequest(router, limit.path, ip).Code, limit.path)
				blocked := performRateLimitRequest(router, limit.path, ip)
				assert.Equal(t, 429, blocked.Code, limit.path)
				assert.NotEmpty(t, blocked.Header().Get("Retry-After"))
				for _, other := range limits {
					if other.path != limit.path {
						assert.Equal(t, 204, performRateLimitRequest(router, other.path, ip).Code, other.path)
					}
				}
				limit.enabled.Store(false)
				assert.Equal(t, 204, performRateLimitRequest(router, limit.path, ip).Code, limit.path)
			}
		})
	}
}

func performRateLimitRequest(router http.Handler, path string, remoteAddr string) *httptest.ResponseRecorder {
	return performRateLimitRequestWithHeaders(router, path, remoteAddr, nil)
}

func performRateLimitRequestWithHeaders(router http.Handler, path string, remoteAddr string, headers map[string]string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.RemoteAddr = remoteAddr
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	router.ServeHTTP(recorder, request)
	return recorder
}

func TestIPRateLimiterSeparatesUsersBehindSameCDNProxy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("TRUSTED_PROXIES", "")
	router := gin.New()
	require.NoError(t, ConfigureTrustedProxies(router))
	inMemoryRateLimiter.Init(common.RateLimitKeyExpirationDuration)
	router.GET("/limited", func(c *gin.Context) {
		memoryRateLimiter(c, 1, 60, "CDN-REAL-IP")
	}, func(c *gin.Context) {
		c.Status(http.StatusNoContent)
	})

	cdnForwardedChain := "203.0.113.99, 198.51.100.20"
	firstUserHeaders := map[string]string{
		"X-Real-IP":       "203.0.113.10",
		"X-Forwarded-For": cdnForwardedChain,
	}
	secondUserHeaders := map[string]string{
		"X-Real-IP":       "203.0.113.11",
		"X-Forwarded-For": cdnForwardedChain,
	}

	assert.Equal(t, http.StatusNoContent, performRateLimitRequestWithHeaders(router, "/limited", "172.20.0.2:12345", firstUserHeaders).Code)
	assert.Equal(t, http.StatusNoContent, performRateLimitRequestWithHeaders(router, "/limited", "172.20.0.2:12345", secondUserHeaders).Code)
	assert.Equal(t, http.StatusTooManyRequests, performRateLimitRequestWithHeaders(router, "/limited", "172.20.0.2:12345", firstUserHeaders).Code)
}

func TestRedisIPRateLimiterThresholdTTLAndNamespace(t *testing.T) {
	gin.SetMode(gin.TestMode)
	redisServer, _ := useRateLimitMiniRedis(t)

	router := gin.New()
	require.NoError(t, router.SetTrustedProxies(nil))
	router.GET("/limited", rateLimitFactory(2, 37, "TEST"), func(c *gin.Context) {
		c.Status(http.StatusNoContent)
	})

	remoteAddr := "192.0.2.10:12345"
	legacyKey := "rateLimit:TEST192.0.2.10"
	_, err := redisServer.Push(legacyKey, "legacy-list-entry")
	require.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, performRateLimitRequest(router, "/limited", remoteAddr).Code)
	assert.Equal(t, http.StatusNoContent, performRateLimitRequest(router, "/limited", remoteAddr).Code)
	limitedResponse := performRateLimitRequest(router, "/limited", remoteAddr)
	assert.Equal(t, http.StatusTooManyRequests, limitedResponse.Code)
	assert.Equal(t, "37", limitedResponse.Header().Get("Retry-After"))

	key := redisIPRateLimitKey("TEST", "192.0.2.10")
	count, err := redisServer.Get(key)
	require.NoError(t, err)
	assert.Equal(t, "3", count)
	assert.Equal(t, 37*time.Second, redisServer.TTL(key))
	assert.True(t, redisServer.Exists(legacyKey), "the v2 counter must not touch an old list key")
}

func TestRedisUserRateLimiterUsesSharedFixedWindow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	redisServer, _ := useRateLimitMiniRedis(t)

	router := gin.New()
	router.GET(
		"/limited",
		func(c *gin.Context) { c.Set("id", 42) },
		userRateLimitFactory(1, 23, "USER"),
		func(c *gin.Context) { c.Status(http.StatusNoContent) },
	)

	assert.Equal(t, http.StatusNoContent, performRateLimitRequest(router, "/limited", "192.0.2.20:12345").Code)
	assert.Equal(t, http.StatusTooManyRequests, performRateLimitRequest(router, "/limited", "198.51.100.20:12345").Code)

	key := redisUserRateLimitKey("USER", 42)
	assert.True(t, redisServer.Exists(key))
	assert.Equal(t, 23*time.Second, redisServer.TTL(key))
}

func TestRedisEmailVerificationRateLimiterPreservesResponseAndTTL(t *testing.T) {
	gin.SetMode(gin.TestMode)
	redisServer, _ := useRateLimitMiniRedis(t)

	router := gin.New()
	require.NoError(t, router.SetTrustedProxies(nil))
	router.GET("/verify", EmailVerificationRateLimit(), func(c *gin.Context) {
		c.Status(http.StatusNoContent)
	})

	remoteAddr := "192.0.2.30:12345"
	assert.Equal(t, http.StatusNoContent, performRateLimitRequest(router, "/verify", remoteAddr).Code)
	assert.Equal(t, http.StatusNoContent, performRateLimitRequest(router, "/verify", remoteAddr).Code)
	response := performRateLimitRequest(router, "/verify", remoteAddr)
	assert.Equal(t, http.StatusTooManyRequests, response.Code)
	assert.JSONEq(t, `{"success":false,"message":"发送过于频繁，请等待 30 秒后再试"}`, response.Body.String())

	key := redisIPRateLimitKey(EmailVerificationRateLimitMark, "192.0.2.30")
	assert.True(t, redisServer.Exists(key))
	assert.Equal(t, time.Duration(EmailVerificationDuration)*time.Second, redisServer.TTL(key))
}

func TestRedisFixedWindowIsAtomicUnderConcurrency(t *testing.T) {
	redisServer, _ := useRateLimitMiniRedis(t)
	const (
		requestCount = 20
		maximumCount = 7
		duration     = int64(41)
	)
	key := redisIPRateLimitKey("CONCURRENT", "192.0.2.40")

	var allowedCount atomic.Int64
	errorsFound := make(chan error, requestCount)
	var waitGroup sync.WaitGroup
	waitGroup.Add(requestCount)
	for range requestCount {
		go func() {
			defer waitGroup.Done()
			allowed, _, _, err := redisFixedWindowTake(context.Background(), key, maximumCount, duration)
			if err != nil {
				errorsFound <- err
				return
			}
			if allowed {
				allowedCount.Add(1)
			}
		}()
	}
	waitGroup.Wait()
	close(errorsFound)
	for err := range errorsFound {
		require.NoError(t, err)
	}

	assert.Equal(t, int64(maximumCount), allowedCount.Load())
	count, err := redisServer.Get(key)
	require.NoError(t, err)
	assert.Equal(t, "20", count)
	assert.Equal(t, time.Duration(duration)*time.Second, redisServer.TTL(key))
}

func TestRedisFixedWindowResetsAtBoundary(t *testing.T) {
	redisServer, _ := useRateLimitMiniRedis(t)
	const duration = int64(10)
	key := redisIPRateLimitKey("BOUNDARY", "192.0.2.50")

	for range 2 {
		allowed, _, _, err := redisFixedWindowTake(context.Background(), key, 2, duration)
		require.NoError(t, err)
		assert.True(t, allowed)
	}
	allowed, _, _, err := redisFixedWindowTake(context.Background(), key, 2, duration)
	require.NoError(t, err)
	assert.False(t, allowed)

	// This reset is intentional fixed-window behavior. A client can consume one
	// full allowance immediately before and another immediately after a boundary.
	redisServer.FastForward(time.Duration(duration) * time.Second)
	for range 2 {
		allowed, _, _, err = redisFixedWindowTake(context.Background(), key, 2, duration)
		require.NoError(t, err)
		assert.True(t, allowed)
	}
}

func TestRedisFixedWindowRepairsCounterWithoutTTL(t *testing.T) {
	redisServer, _ := useRateLimitMiniRedis(t)
	const duration = int64(29)
	key := redisIPRateLimitKey("MISSING-TTL", "192.0.2.51")
	redisServer.Set(key, "5")

	allowed, count, ttl, err := redisFixedWindowTake(context.Background(), key, 3, duration)
	require.NoError(t, err)
	assert.False(t, allowed)
	assert.Equal(t, int64(6), count)
	assert.Equal(t, duration, ttl)
	assert.Equal(t, time.Duration(duration)*time.Second, redisServer.TTL(key))

	redisServer.FastForward(time.Duration(duration) * time.Second)
	assert.False(t, redisServer.Exists(key), "a recovered counter must not remain permanently rate-limited")
}

func TestRedisFailurePolicies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	_, redisClient := useRateLimitMiniRedis(t)
	require.NoError(t, redisClient.Close())

	router := gin.New()
	require.NoError(t, router.SetTrustedProxies(nil))
	router.GET("/ip", rateLimitFactory(1, 30, "FAIL-IP"), func(c *gin.Context) {
		c.Status(http.StatusNoContent)
	})
	router.GET(
		"/user",
		func(c *gin.Context) { c.Set("id", 7) },
		userRateLimitFactory(1, 30, "FAIL-USER"),
		func(c *gin.Context) { c.Status(http.StatusNoContent) },
	)
	router.GET("/email", EmailVerificationRateLimit(), func(c *gin.Context) {
		c.Status(http.StatusNoContent)
	})

	ipResponse := performRateLimitRequest(router, "/ip", "192.0.2.60:12345")
	assert.Equal(t, http.StatusInternalServerError, ipResponse.Code)
	assert.Empty(t, ipResponse.Body.String())
	userResponse := performRateLimitRequest(router, "/user", "192.0.2.61:12345")
	assert.Equal(t, http.StatusInternalServerError, userResponse.Code)
	assert.Empty(t, userResponse.Body.String())
	assert.Equal(t, http.StatusNoContent, performRateLimitRequest(router, "/email", "192.0.2.62:12345").Code)
}
