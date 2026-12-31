// Package router mengagregasi route aplikasi pada engine Gin.
// Ini padanan Go dari `src/router/indext.ts` di template Express.
//
// Endpoint inti middleware: proxy `/v1/*` ke 9Router (skill, context pack, dan
// catatan memori disisipkan pada `/v1/chat/completions`), API skill di
// `/api/skills`, log pemakaian di `/api/usage-logs`, eval skill di
// `/api/evals`, context pack di `/api/context-packs`, catatan memori di
// `/api/memory-notes`, koneksi MCP (Figma, Canva, ...) di `/api/mcp`, dan
// gambar hasil generate di `/images/<nama>`.
package router

import (
	"context"
	"crypto/sha256"
	"github.com/Bauagg/middleware-skill-ai/internal/clients/loginbrowser"
	"os"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/Bauagg/middleware-skill-ai/internal/clients"
	"github.com/Bauagg/middleware-skill-ai/internal/config"
	"github.com/Bauagg/middleware-skill-ai/internal/database"
	"github.com/Bauagg/middleware-skill-ai/internal/logger"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/jwtauth"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/secretbox"
	"github.com/Bauagg/middleware-skill-ai/internal/services/aiaccount"
	"github.com/Bauagg/middleware-skill-ai/internal/services/apikey"
	"github.com/Bauagg/middleware-skill-ai/internal/services/auth"
	"github.com/Bauagg/middleware-skill-ai/internal/services/contextpack"
	"github.com/Bauagg/middleware-skill-ai/internal/services/eval"
	"github.com/Bauagg/middleware-skill-ai/internal/services/imagegen"
	"github.com/Bauagg/middleware-skill-ai/internal/services/mcp"
	"github.com/Bauagg/middleware-skill-ai/internal/services/mcpinstall"
	"github.com/Bauagg/middleware-skill-ai/internal/services/memorynote"
	"github.com/Bauagg/middleware-skill-ai/internal/services/proxy"
	"github.com/Bauagg/middleware-skill-ai/internal/services/skillcache"
	"github.com/Bauagg/middleware-skill-ai/internal/services/skillfallback"
	"github.com/Bauagg/middleware-skill-ai/internal/services/skillindex"
	"github.com/Bauagg/middleware-skill-ai/internal/services/skillstore"
	"github.com/Bauagg/middleware-skill-ai/internal/services/usagelog"
	"github.com/Bauagg/middleware-skill-ai/internal/services/websearch"
)

// Register menyiapkan semua route aplikasi dan menyambungkan antar service
// (wiring terpusat). db dipakai untuk log pemakaian dan hasil eval di PostgreSQL.
//
// Fungsi yang dikembalikan dipanggil saat server dimatikan, setelah request
// terakhir selesai: menulis sisa log pemakaian ke database.
func Register(r *gin.Engine, db *gorm.DB, cfg *config.Config, tokens *jwtauth.Issuer, userKeys *apikey.Service) (shutdown func(ctx context.Context)) {
	// tabel transaksi dibuat/diperbarui otomatis saat start
	if err := database.Migrate(db,
		&usagelog.UsageLog{}, &eval.EvalRun{},
		&contextpack.ContextPack{}, &memorynote.MemoryNote{},
		&mcp.Credential{}, &mcp.UserServer{}, &imagegen.GeneratedImage{},
		&auth.User{}, &apikey.APIKey{}, &mcpinstall.Install{}, &mcpinstall.Instance{},
		&aiaccount.Provider{}, &aiaccount.Account{}, &aiaccount.GeneratedVideo{},
	); err != nil {
		logger.Fatal("migrasi database gagal", zap.Error(err))
	}

	// kolom + index pencarian teks catatan memori (generated column, di luar AutoMigrate)
	noteRepo := memorynote.NewRepository(db)
	if err := noteRepo.Migrate(); err != nil {
		logger.Fatal("migrasi pencarian catatan memori gagal", zap.Error(err))
	}
	// index unik lama dari sebelum ada user_id (nama/kredensial unik global)
	packRepo := contextpack.NewRepository(db)
	if err := packRepo.Migrate(); err != nil {
		logger.Fatal("migrasi context pack gagal", zap.Error(err))
	}
	if err := mcp.NewRepository(db, nil).Migrate(); err != nil {
		logger.Fatal("migrasi kredensial mcp gagal", zap.Error(err))
	}

	api := r.Group("/api")

	// akun: register/login/refresh untuk user yang tidak datang dari aplikasi
	// pihak ketiga; akun admin (pemilik aplikasi) dibuat dari ADMIN_EMAIL
	authService := auth.NewService(auth.NewRepository(db), tokens)
	adminCtx, adminCancel := context.WithTimeout(context.Background(), 15*time.Second)
	if err := authService.EnsureAdmin(adminCtx, cfg.Auth.AdminEmail, cfg.Auth.AdminPassword); err != nil {
		logger.Error("akun admin gagal disiapkan", zap.Error(err))
	}
	adminCancel()
	auth.RegisterRoutes(api.Group("/auth"), auth.NewController(authService))
	// secret key user untuk aplikasi lain (halaman Profil)
	apikey.RegisterRoutes(api.Group("/api-keys"), apikey.NewController(userKeys))
	api.GET("/ping", func(c *gin.Context) {
		c.JSON(200, gin.H{"message": "pong"})
	})

	// layanan luar: 9Router (proxy + panggilan middleware sendiri) dan Redis
	nineRouter := clients.NewNineRouter(cfg.Router.AllowPrivate)
	redis := newRedis(cfg)
	cache := skillcache.NewService(redis, cfg.Skill.SelectionTTL, cfg.Skill.SessionTTL)

	// skills: folder skill = sumber utama, tanpa database (lihat dokumen desain).
	// skillindex membaca folder yang sama untuk membangun index pencarian.
	skillRepo := skillstore.NewRepository(cfg.App.UploadPath)
	indexService := skillindex.NewService(skillRepo, skillindex.NewRepository(),
		skillindex.Options{
			MinScore:        cfg.Skill.MinScore,
			SwitchRatio:     cfg.Skill.SwitchRatio,
			AmbiguousRatio:  cfg.Skill.AmbiguousRatio,
			MinSimilarity:   cfg.Skill.MinSimilarity,
			SwitchMargin:    cfg.Skill.SwitchMargin,
			AmbiguousMargin: cfg.Skill.AmbiguousMargin,
			EmbedTimeout:    cfg.Embedding.Timeout,
		},
		skillindex.Deps{
			Embedder: newEmbedder(cfg),
			Fallback: newFallback(cfg, nineRouter),
		},
	)

	// muat index sekali saat start; errornya sudah dicatat oleh Reload, dan index
	// kosong tidak menghentikan server (request tetap diteruskan tanpa skill)
	_ = indexService.Reload()

	// file yang diubah langsung di disk dimuat ulang otomatis (0 = dimatikan)
	go indexService.Watch(context.Background(), cfg.Skill.WatchInterval)

	// index juga dibangun ulang segera setiap kali upload skill berhasil
	skillService := skillstore.NewService(skillRepo, func() { _ = indexService.Reload() })

	skillsGroup := api.Group("/skills")
	skillstore.RegisterRoutes(skillsGroup, skillstore.NewController(skillService, cfg.Skill.Budgets))
	skillindex.RegisterRoutes(skillsGroup, skillindex.NewController(indexService))

	// log pemakaian: dicatat proxy di latar belakang, dibaca lewat /api/usage-logs
	usageService := usagelog.NewService(usagelog.NewRepository(db))
	usagelog.RegisterRoutes(api.Group("/usage-logs"), usagelog.NewController(usageService))

	// eval skill: soal di skills/<nama>/EVAL.yaml, hasil di t_eval_runs
	evalService := eval.NewService(eval.Deps{
		LLM:         nineRouter,
		Renderer:    skillService,
		Files:       skillRepo,
		Store:       eval.NewRepository(db),
		Concurrency: cfg.Eval.Concurrency,
	})
	eval.RegisterRoutes(api.Group("/evals"), eval.NewController(evalService))

	// memori (Tahap 4): context pack (m_context_packs) selalu disisipkan,
	// catatan memori (t_memory_notes) hanya yang cocok dengan pesan user
	packService := contextpack.NewService(packRepo, cfg.Memory.ContextPackMaxTokens)
	contextpack.RegisterRoutes(api.Group("/context-packs"), contextpack.NewController(packService))

	noteService := memorynote.NewService(noteRepo, nineRouter, memorynote.Options{
		MaxNotes:           cfg.Memory.MaxNotes,
		NoteMaxTokens:      cfg.Memory.NoteMaxTokens,
		MinMatch:           cfg.Memory.MinMatch,
		LookupTimeout:      cfg.Memory.LookupTimeout,
		NoteTTL:            cfg.Memory.NoteTTL,
		ExtractEnabled:     cfg.Memory.ExtractEnabled,
		ExtractTimeout:     cfg.Memory.ExtractTimeout,
		ExtractConcurrency: cfg.Memory.ExtractConcurrency,
	})
	if noteService.ExtractEnabled() {
		logger.Info("ekstraksi memori aktif (model dan key milik user yang chat)")
	} else {
		logger.Info("MEMORY_EXTRACT_ENABLED=false: ekstraksi memori dimatikan (catatan manual tetap bisa)")
	}
	memorynote.RegisterRoutes(api.Group("/memory-notes"), memorynote.NewController(noteService))

	// MCP: middleware menjadi klien MCP (Figma, Canva, ...) karena 9Router tidak bisa
	mcpService := newMCP(cfg, db, redis)
	mcp.RegisterRoutes(api.Group("/mcp"), mcp.NewController(mcpService))
	// akun AI user (Gemini, ChatGPT, API kompatibel OpenAI, ...): gambar dan
	// video dengan kuota akun itu
	aiService := newAIAccounts(cfg, db, r, api)
	// pembuat gambar lewat chat: tool generate_image + penyaji /images/<nama>
	imageService := newImageGen(cfg, db, r, api, aiService)

	// sumber tool untuk model: MCP dan pembuat gambar (masing-masing boleh mati)
	var sources proxy.ToolSources
	// MCP selalu ikut: server bisa ditambah lewat chat saat berjalan
	sources = append(sources, mcpService)
	go mcpService.Run(context.Background())
	if imageService.Enabled() {
		sources = append(sources, imageService)
	}
	if aiService.Enabled() {
		sources = append(sources, aiService) // tool generate_video
	}
	// bantu-sambung lewat chat: status server MCP (mcp.json) + link login
	sources = append(sources, mcp.NewConnectTool(mcpService))

	// pasang MCP dari GitHub lewat chat: clone ke open_source_mcp, persetujuan
	// admin, data rahasia lewat form, lalu dijalankan di container terpisah
	installService := newMCPInstall(cfg, db, mcpService)
	mcpinstall.RegisterRoutes(api.Group("/mcp/installs"), mcpinstall.NewController(installService))
	go installService.Run(context.Background())
	sources = append(sources, mcpinstall.NewTool(installService))

	// pencarian web lewat SearXNG (tool web_search) + endpoint cek /api/web-search
	var searcher websearch.Searcher
	if cfg.WebSearch.URL != "" {
		searcher = clients.NewSearXNG(cfg.WebSearch.URL)
		logger.Info("web search aktif", zap.String("url", cfg.WebSearch.URL))
	} else {
		logger.Info("WEB_SEARCH_URL kosong: web search dimatikan")
	}
	webService := websearch.NewService(searcher, cfg.WebSearch.MaxResults, cfg.WebSearch.Timeout)
	websearch.RegisterRoutes(api.Group("/web-search"), websearch.NewController(webService))
	if webService.Enabled() {
		sources = append(sources, webService)
	}

	// buat skill baru lewat chat (model menulis isinya)
	sources = append(sources, skillstore.NewCreateTool(skillService, cfg.App.BaseURL))

	// impor skill dari GitHub lewat chat (selalu aktif)
	sources = append(sources, skillstore.NewImportTool(skillService, clients.NewGitHub(), cfg.App.BaseURL))
	var tools proxy.Tools
	if len(sources) > 0 {
		tools = sources
	}

	// proxy ke 9Router: client OpenAI-compatible cukup mengarah ke middleware ini
	// akun AI user menjawab chat bila 9Router-nya habis atau error
	var fallback proxy.Fallback
	if aiService.Enabled() {
		fallback = aiService
	}
	proxyService := proxy.NewService(proxy.Deps{
		Selector:      indexService,
		Renderer:      skillService,
		Cache:         cache,
		Upstream:      nineRouter,
		Recorder:      usageService,
		ContextPacks:  packService,
		Memory:        noteService,
		Tools:         tools,
		Fallback:      fallback,
		ToolMaxSteps:  cfg.MCP.MaxSteps,
		ToolMaxTime:   cfg.MCP.MaxTime,
		ToolMaxTokens: cfg.MCP.TotalMaxTokens,
		Budgets:       cfg.Skill.Budgets,
	})
	// gambar & video dari aplikasi lain (POST /v1/images/*, /v1/videos/generations) ikut disimpan ke Galeri
	proxy.RegisterRoutes(r, proxy.NewController(proxyService, imagegen.NewController(imageService), aiaccount.NewController(aiService)))

	return func(ctx context.Context) {
		usageService.Close(ctx)
	}
}

// newRedis menyambung ke Redis (cache skill dan state login MCP). Redis wajib
// terhubung saat start (seperti database): bila tidak terjangkau, server
// berhenti. Setelah berjalan, Redis yang mati tidak menghentikan request: cache
// dilewati (status "off") sampai Redis pulih.
func newRedis(cfg *config.Config) *clients.Redis {
	rc := clients.NewRedis(cfg.Redis.Addr, cfg.Redis.Password, cfg.Redis.DB, cfg.Redis.Timeout)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := rc.Ping(ctx); err != nil {
		logger.Fatal("redis connection failed", zap.String("addr", cfg.Redis.Addr), zap.Error(err))
	}
	logger.Info("redis connected", zap.String("addr", cfg.Redis.Addr))
	return rc
}

// newImageGen menyiapkan pembuat gambar. Model gambar diambil dari akun
// 9Router user saat dibutuhkan; tool hanya ditawarkan bila akun itu punya.
// Akun AI user (bila ada) dicoba lebih dulu, 9Router user jadi cadangan.
func newImageGen(cfg *config.Config, db *gorm.DB, r *gin.Engine, api *gin.RouterGroup, ai *aiaccount.Service) *imagegen.Service {
	repo, err := imagegen.NewRepository(cfg.Image.Path, db)
	if err != nil {
		logger.Fatal("folder gambar tidak bisa dibuat", zap.String("path", cfg.Image.Path), zap.Error(err))
	}
	gen := clients.NewImageClient(cfg.Router.AllowPrivate)
	var source imagegen.Generator = gen
	if ai.Enabled() {
		source = ai.NewImageSource(gen)
	}
	svc := imagegen.NewService(source, repo, imagegen.Options{
		Size:    cfg.Image.Size,
		BaseURL: cfg.App.BaseURL,
	})
	imagegen.RegisterRoutes(r, api, imagegen.NewController(svc))
	return svc
}

// newAIAccounts menyiapkan akun AI user. Rahasia akun (cookie, API key)
// disimpan terenkripsi dengan MCP_TOKEN_KEY; tanpa kunci itu fitur mati.
func newAIAccounts(cfg *config.Config, db *gorm.DB, r *gin.Engine, api *gin.RouterGroup) *aiaccount.Service {
	repo, err := aiaccount.NewRepository(db, aiaccount.VideoPath)
	if err != nil {
		logger.Fatal("folder video tidak bisa dibuat", zap.String("path", aiaccount.VideoPath), zap.Error(err))
	}
	if err := repo.Migrate(); err != nil {
		logger.Fatal("migrasi akun AI gagal", zap.Error(err))
	}
	var box *secretbox.Box
	if cfg.MCP.TokenKey != "" {
		if box, err = secretbox.New(cfg.MCP.TokenKey); err != nil {
			logger.Fatal("MCP_TOKEN_KEY tidak valid", zap.Error(err))
		}
	}
	// alamat API provider diisi admin, jadi boleh menuju jaringan internal
	svc := aiaccount.NewService(repo, box, cfg.App.BaseURL, clients.NewImageClient(true))
	svc.SetLoginPool(newLoginPool(cfg))
	if err := svc.Seed(context.Background()); err != nil {
		logger.Fatal("provider AI bawaan gagal dibuat", zap.Error(err))
	}
	aiaccount.RegisterRoutes(r, api, aiaccount.NewController(svc))
	if svc.Enabled() {
		svc.Start(context.Background())
		logger.Info("akun AI aktif")
	} else {
		logger.Info("MCP_TOKEN_KEY kosong: akun AI dimatikan")
	}
	return svc
}

// newLoginPool memilih sumber browser login akun AI. Bila LOGIN_BROWSER_IMAGE
// dan MCP_DOCKER_HOST diisi, tiap login mendapat container browser sendiri
// yang dihapus sesudah login selesai (tidak memakan RAM saat tidak dipakai,
// dan beberapa user bisa login bersamaan). Tanpa itu dipakai satu browser
// bersama (service login-browser), hanya satu login sekaligus.
func newLoginPool(cfg *config.Config) loginbrowser.Pool {
	if cfg.MCP.LoginBrowserImage == "" || cfg.MCP.DockerHost == "" {
		logger.Info("browser login: satu browser bersama (service login-browser)")
		return loginbrowser.NewSharedPool()
	}
	d, err := clients.NewDocker(cfg.MCP.DockerHost)
	if err != nil {
		logger.Fatal("MCP_DOCKER_HOST tidak valid", zap.Error(err))
	}
	pool := loginbrowser.NewDockerPool(d, loginbrowser.DockerOptions{
		Image:        cfg.MCP.LoginBrowserImage,
		Network:      cfg.MCP.LoginBrowserNetwork,
		Prefix:       cfg.MCP.LoginBrowserPrefix,
		AllowHost:    cfg.MCP.LoginBrowserAllowHost,
		Max:          cfg.MCP.LoginBrowserMax,
		MemoryMB:     int64(cfg.MCP.LoginBrowserMemoryMB),
		MinFreeMB:    int64(cfg.MCP.LoginBrowserMinFreeMB),
		StartTimeout: cfg.MCP.LoginBrowserStartTimeout,
		MaxAge:       aiaccount.LoginMaxAge,
		Warm:         cfg.MCP.LoginBrowserWarm,
	})
	// browser yang tertinggal (middleware restart di tengah login) dibuang saat
	// start, lalu dicek tiap menit
	if r, ok := pool.(loginbrowser.Reaper); ok {
		go func() {
			for {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				if n, err := r.Reap(ctx); err != nil {
					logger.Warn("bersihkan browser login gagal", zap.Error(err))
				} else if n > 0 {
					logger.Info("browser login tertinggal dihapus", zap.Int("jumlah", n))
				}
				cancel()
				// cadangan hangat (LOGIN_BROWSER_WARM) dinyalakan lagi bila belum ada
				if w, ok := pool.(loginbrowser.Warmer); ok {
					w.Refill(context.Background())
				}
				time.Sleep(time.Minute)
			}
		}()
	}
	logger.Info("browser login: satu container per login",
		zap.String("image", cfg.MCP.LoginBrowserImage), zap.Int("max", cfg.MCP.LoginBrowserMax), zap.Int("cadangan", cfg.MCP.LoginBrowserWarm))
	return pool
}

// linkKey menurunkan kunci tanda tangan link login MCP dari MCP_TOKEN_KEY
// (kosong bila kunci tidak diisi).
func linkKey(tokenKey string) []byte {
	if tokenKey == "" {
		return nil
	}
	sum := sha256.Sum256([]byte("mcp-login-link\x00" + tokenKey))
	return sum[:]
}

// newMCP membaca daftar server MCP dari MCP_CONFIG_PATH. File tidak ada =
// MCP dimatikan. Bila ada server aktif, MCP_TOKEN_KEY wajib diisi (token login
// disimpan terenkripsi); server berhenti bila tidak.
func newMCP(cfg *config.Config, db *gorm.DB, kv mcp.KV) *mcp.Service {
	repo := mcp.NewRepository(db, kv)
	fileCfg, found, err := repo.LoadConfig(cfg.MCP.ConfigPath)
	if err != nil {
		logger.Fatal("konfigurasi MCP tidak valid", zap.Error(err))
	}
	if !found {
		logger.Info("file MCP tidak ada: MCP dimatikan", zap.String("path", cfg.MCP.ConfigPath))
	}

	var box *secretbox.Box
	enabled := 0
	for _, s := range fileCfg.Servers {
		if s.IsEnabled() {
			enabled++
		}
	}
	// kunci dipakai bila ada server aktif, dan juga untuk server yang nanti
	// ditambahkan lewat chat (login OAuth butuh tempat menyimpan token)
	if enabled > 0 || cfg.MCP.TokenKey != "" {
		if box, err = secretbox.New(cfg.MCP.TokenKey); err != nil {
			logger.Fatal("MCP_TOKEN_KEY tidak valid (wajib bila ada server MCP aktif)", zap.Error(err))
		}
		logger.Info("mcp aktif", zap.Int("servers", enabled))
	}

	return mcp.NewService(repo, box, fileCfg, mcp.Options{
		MaxTools:        cfg.MCP.MaxTools,
		MinScore:        cfg.MCP.MinScore,
		ToolTimeout:     cfg.MCP.ToolTimeout,
		ResultMaxTokens: cfg.MCP.ResultMaxTokens,
		RefreshInterval: cfg.MCP.RefreshInterval,
		BaseURL:         cfg.App.BaseURL,
		LinkKey:         linkKey(cfg.MCP.TokenKey),
	})
}

// newMCPInstall menyiapkan pemasangan MCP dari GitHub. Fitur hanya aktif bila
// MCP_DOCKER_HOST dan MCP_TOKEN_KEY diisi; tanpa itu, chat menjawab bahwa
// fitur belum diaktifkan.
func newMCPInstall(cfg *config.Config, db *gorm.DB, reg mcpinstall.Registrar) *mcpinstall.Service {
	if err := os.MkdirAll(cfg.MCP.ReposPath, 0o755); err != nil {
		logger.Fatal("folder clone MCP tidak bisa dibuat", zap.String("path", cfg.MCP.ReposPath), zap.Error(err))
	}
	var docker mcpinstall.Containers
	if cfg.MCP.DockerHost != "" {
		d, err := clients.NewDocker(cfg.MCP.DockerHost)
		if err != nil {
			logger.Fatal("MCP_DOCKER_HOST tidak valid", zap.Error(err))
		}
		docker = d
	}
	var box *secretbox.Box
	if cfg.MCP.TokenKey != "" {
		b, err := secretbox.New(cfg.MCP.TokenKey)
		if err != nil {
			logger.Fatal("MCP_TOKEN_KEY tidak valid", zap.Error(err))
		}
		box = b
	}
	var key []byte
	if cfg.MCP.TokenKey != "" {
		sum := sha256.Sum256([]byte("mcp-env-link\x00" + cfg.MCP.TokenKey))
		key = sum[:]
	}
	svc := mcpinstall.NewService(mcpinstall.NewRepository(db), docker, clients.NewGitHub(), reg, box, mcpinstall.Options{
		ReposPath:       cfg.MCP.ReposPath,
		Image:           cfg.MCP.RunnerImage,
		ContainerPrefix: cfg.MCP.ContainerPrefix,
		Network:         cfg.MCP.DockerNetwork,
		PublishHost:     cfg.MCP.RunnerPublishHost,
		MemoryMB:        int64(cfg.MCP.RunnerMemoryMB),
		CPUs:            cfg.MCP.RunnerCPUs,
		StartTimeout:    cfg.MCP.RunnerStartTimeout,
		BaseURL:         cfg.App.BaseURL,
		LinkKey:         key,
	})
	if svc.Enabled() {
		logger.Info("pasang MCP dari GitHub aktif", zap.String("network", cfg.MCP.DockerNetwork), zap.String("image", cfg.MCP.RunnerImage))
	} else {
		logger.Info("pasang MCP dari GitHub mati (isi MCP_DOCKER_HOST dan MCP_TOKEN_KEY untuk mengaktifkan)")
	}
	return svc
}

// newEmbedder membuat klien embedding bila EMBEDDING_MODEL diisi; nil berarti
// embedding dimatikan (seleksi memakai BM25). Bila diisi, layanan embedding
// wajib terjangkau saat start: server berhenti bila tidak. Setelah berjalan,
// embedding yang gagal membuat seleksi kembali ke BM25 untuk request itu.
func newEmbedder(cfg *config.Config) skillindex.Embedder {
	if cfg.Embedding.Model == "" {
		logger.Info("EMBEDDING_MODEL kosong: seleksi skill memakai BM25")
		return nil
	}

	emb := clients.NewEmbedder(cfg.Embedding.BaseURL, cfg.Embedding.APIKey, cfg.Embedding.Model)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := emb.Embed(ctx, []string{"cek koneksi embedding"}); err != nil {
		logger.Fatal("embedding connection failed",
			zap.String("url", cfg.Embedding.BaseURL.String()), zap.String("model", cfg.Embedding.Model), zap.Error(err))
	}
	logger.Info("embedding connected", zap.String("model", cfg.Embedding.Model))
	return emb
}

// newFallback membuat pemilih cadangan; nil berarti dimatikan (skor ambigu
// diputuskan dari skor saja). Modelnya sama dengan model chat user.
func newFallback(cfg *config.Config, llm skillfallback.Completer) skillindex.Fallback {
	if !cfg.Skill.FallbackEnabled {
		logger.Info("SKILL_FALLBACK_ENABLED=false: pemilih cadangan dimatikan")
		return nil
	}
	logger.Info("pemilih cadangan aktif (model dan key milik user yang chat)")
	return skillfallback.NewService(llm, true, cfg.Skill.FallbackTimeout)
}
