package middleware

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"go.uber.org/zap"

	"github.com/Bauagg/middleware-skill-ai/internal/clients"
	"github.com/Bauagg/middleware-skill-ai/internal/logger"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/jwtauth"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/response"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/userctx"
)

// APIKeyHeader adalah header yang membawa secret key aplikasi pihak ketiga.
const APIKeyHeader = "X-API-Key"

// userKeyPrefix menandai secret key user (lihat apikey.Prefix).
const userKeyPrefix = "msk_"

// UserLookup mencari akun m_users dari isi header X-User-Id (id akun atau
// email). Mengembalikan id akun, atau "" bila belum terdaftar.
type UserLookup func(ctx context.Context, ref string) (string, error)

// Auth mengenali siapa pemanggil. Ada dua cara masuk:
//
//  1. Token login (user yang register/login di middleware, mis. web
//     middleware AI): header Authorization: Bearer <access_token>. user_id dan
//     role diambil dari token; header X-User-Id diabaikan.
//  2. Secret key user (dibuat di halaman Profil, berawalan "msk_"): header
//     X-API-Key, atau Authorization: Bearer <key> supaya SDK OpenAI cukup
//     diisi key ini. user_id = pemilik key; header X-User-Id diabaikan.
//  3. Key aplikasi pihak ketiga (mis. Luma): header X-API-Key yang cocok
//     dengan API_KEYS, dan user-nya di header X-User-Id. User harus sudah
//     terdaftar di middleware (m_users); X-User-Id berisi id atau email
//     akunnya.
//
// Cara 2 dan 3 membuat skill, MCP, dan data lain user sama dengan saat ia
// login di web middleware. Pihak ketiga tidak login; selalu dianggap role user.
// Endpoint yang dibuka langsung oleh browser (health check, file gambar, alur
// login MCP) dan register/login/refresh tidak butuh semuanya.
func Auth(keys []string, tokens *jwtauth.Issuer, lookup, userKeys UserLookup) gin.HandlerFunc {
	users := newUserCache(lookup)

	// key dibandingkan dalam bentuk hash berukuran tetap, supaya perbandingan
	// constant-time tidak membocorkan panjang key
	hashes := make([][32]byte, 0, len(keys))
	for _, k := range keys {
		hashes = append(hashes, sha256.Sum256([]byte(k)))
	}
	validKey := func(got string) bool {
		if got == "" {
			return false
		}
		sum := sha256.Sum256([]byte(got))
		ok := 0
		for _, h := range hashes {
			ok |= subtle.ConstantTimeCompare(sum[:], h[:])
		}
		return ok == 1
	}

	return func(c *gin.Context) {
		if public(c) {
			c.Next()
			return
		}

		// SDK OpenAI selalu mengirim "Authorization: Bearer <api_key>", jadi
		// hanya isi yang berbentuk JWT yang diperlakukan sebagai token login
		bearer := bearerToken(c)
		key := strings.TrimSpace(c.GetHeader(APIKeyHeader))
		if key == "" && strings.HasPrefix(bearer, userKeyPrefix) {
			key = bearer
		}

		// secret key user: pemiliknya langsung diketahui
		if strings.HasPrefix(key, userKeyPrefix) {
			id, err := userKeys(c.Request.Context(), key)
			if err != nil {
				logger.Error("cek secret key gagal", zap.Error(err))
				fail(c, http.StatusServiceUnavailable, "gagal mengecek secret key, coba lagi sebentar", "server_error")
				return
			}
			if id == "" {
				deny(c, "secret key tidak dikenal atau sudah dihapus: buat key baru di halaman Profil web middleware", "invalid_api_key")
				return
			}
			ctx := userctx.With(userctx.WithRole(c.Request.Context(), userctx.RoleUser), id)
			c.Request = c.Request.WithContext(ctx)
			c.Next()
			return
		}

		if jwtauth.LooksLikeJWT(bearer) {
			claims, err := tokens.Parse(bearer, jwtauth.TypeAccess)
			if err == nil {
				ctx := userctx.WithToken(userctx.WithRole(userctx.With(c.Request.Context(), claims.Subject), claims.Role))
				c.Request = c.Request.WithContext(ctx)
				c.Next()
				return
			}
			// token login rusak/kedaluwarsa: tetap boleh lewat bila membawa X-API-Key
			if !validKey(key) {
				deny(c, "access token tidak valid atau kedaluwarsa, perbarui lewat /api/auth/refresh", "invalid_token")
				return
			}
		}

		if validKey(key) {
			// pihak ketiga selalu role user
			ctx := userctx.WithRole(c.Request.Context(), userctx.RoleUser)
			if ref := userctx.FromHeader(c); ref != "" {
				id, err := users.get(ctx, ref)
				if err != nil {
					logger.Error("cek user X-User-Id gagal", zap.Error(err))
					fail(c, http.StatusServiceUnavailable, "gagal mengecek user, coba lagi sebentar", "server_error")
					return
				}
				if id == "" {
					fail(c, http.StatusForbidden, "user di header "+userctx.Header+" belum terdaftar di middleware: "+
						"daftar dulu di web middleware AI, lalu kirim id akun atau email-nya", "unknown_user")
					return
				}
				// semua endpoint memakai id akun ini (userctx.Resolve), bukan isi header
				ctx = userctx.With(ctx, id)
			}
			c.Request = c.Request.WithContext(ctx)
			c.Next()
			return
		}

		deny(c, "butuh Authorization: Bearer <access_token> (login), secret key dari halaman Profil, atau header "+APIKeyHeader, "invalid_api_key")
	}
}

// bearerToken mengambil token dari header Authorization: Bearer.
func bearerToken(c *gin.Context) string {
	h := strings.TrimSpace(c.GetHeader("Authorization"))
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

// deny menjawab 401: format error OpenAI untuk /v1/* supaya terbaca SDK.
func deny(c *gin.Context, msg, typ string) { fail(c, http.StatusUnauthorized, msg, typ) }

// fail menghentikan request dengan status itu: format error OpenAI untuk
// /v1/* supaya terbaca SDK, format respons biasa untuk yang lain.
func fail(c *gin.Context, status int, msg, typ string) {
	switch {
	case strings.HasPrefix(c.Request.URL.Path, "/v1/"):
		c.Data(status, "application/json", clients.OpenAIErrorBody(msg, typ))
	case status == http.StatusUnauthorized:
		response.Unauthorized(c, msg, nil)
	case status == http.StatusForbidden:
		response.Forbidden(c, msg)
	default:
		response.ServerError(c, msg)
	}
	c.Abort()
}

// userTTL adalah lama hasil cek X-User-Id disimpan, supaya tidak setiap
// request membaca database. User yang belum terdaftar tidak disimpan, jadi
// begitu ia mendaftar langsung bisa dipakai.
const userTTL = time.Minute

// userCache menyimpan hasil UserLookup sebentar.
type userCache struct {
	lookup UserLookup
	mu     sync.Mutex
	items  map[string]cachedUser
}

type cachedUser struct {
	id  string
	exp time.Time
}

func newUserCache(lookup UserLookup) *userCache {
	return &userCache{lookup: lookup, items: map[string]cachedUser{}}
}

func (u *userCache) get(ctx context.Context, ref string) (string, error) {
	key := strings.ToLower(ref)
	now := time.Now()
	u.mu.Lock()
	it, ok := u.items[key]
	u.mu.Unlock()
	if ok && now.Before(it.exp) {
		return it.id, nil
	}

	id, err := u.lookup(ctx, ref)
	if err != nil || id == "" {
		return id, err
	}
	u.mu.Lock()
	if len(u.items) > 10_000 { // batas memori: kosongkan saja, akan terisi lagi
		u.items = map[string]cachedUser{}
	}
	u.items[key] = cachedUser{id: id, exp: now.Add(userTTL)}
	u.mu.Unlock()
	return id, nil
}

// public melaporkan endpoint yang tidak butuh token maupun X-API-Key.
func public(c *gin.Context) bool {
	p := c.Request.URL.Path
	switch {
	case p == "/" || p == "/health":
		return true
	case strings.HasPrefix(p, "/images/"), strings.HasPrefix(p, "/videos/"):
		return true // link gambar/video di jawaban chat (nama file acak)
	case p == "/api/ai/login/vnc" && c.Query("ticket") != "":
		return true // layar login Gemini (WebSocket noVNC), tiket diverifikasi di controller
	case p == "/api/mcp/oauth/callback":
		return true // dipanggil browser setelah login; user dibawa di state login
	case strings.HasPrefix(p, "/api/mcp/servers/") && strings.HasSuffix(p, "/connect") && c.Query("sig") != "":
		return true // link login bertanda tangan dari chat (diverifikasi di controller)
	case strings.HasPrefix(p, "/api/mcp/installs/") && strings.HasSuffix(p, "/env") && c.Query("sig") != "":
		return true // form data rahasia MCP dari link bertanda tangan (diverifikasi di controller)
	case c.Request.Method == http.MethodPost &&
		(p == "/api/auth/register" || p == "/api/auth/login" || p == "/api/auth/refresh"):
		return true // web middleware AI mendaftar/login dari browser, belum punya token
	}
	return false
}
