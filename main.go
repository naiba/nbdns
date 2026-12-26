package main

import (
	"context"
	"errors"
	"log"
	"math/rand"
	"net/http"
	_ "net/http/pprof"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/blang/semver"
	"github.com/miekg/dns"

	"github.com/naiba/nbdns/internal/filter"
	"github.com/naiba/nbdns/internal/handler"
	"github.com/naiba/nbdns/internal/model"
	"github.com/naiba/nbdns/internal/stats"
	"github.com/naiba/nbdns/internal/updater"
	"github.com/naiba/nbdns/internal/web"
	"github.com/naiba/nbdns/pkg/doh"
	"github.com/naiba/nbdns/pkg/logger"
)

var (
	version string

	config   *model.Config
	dataPath string
)

func main() {
	if run, exitCode := parseCommandLine(os.Args[1:], version, os.Stdout); !run {
		os.Exit(exitCode)
	}
	dataPath = detectDataPath()

	// 先创建一个临时 logger 用于读取配置
	tempLogger := logger.New(false)

	config = &model.Config{}
	if err := config.ReadInConfig(dataPath+"/config.json", tempLogger); err != nil {
		panic(err)
	}

	// 先占用 DNS 端口：误启动的第二个实例在读写数据目录、打开缓存和自更新之前就失败退出。
	packetConn, streamListener, err := listenDNS(config.ServeAddr)
	if err != nil {
		log.Fatalf("DNS 端口监听失败（是否已有实例在运行？）: %v", err)
	}

	// 设置默认 Web 监听地址
	if config.WebAddr == "" {
		config.WebAddr = "0.0.0.0:8854"
	}

	// 根据配置创建正式的 logger 和 stats 实例
	debugLogger := logger.New(config.Debug)
	statsRecorder := stats.NewStats()

	// 加载持久化的统计数据
	if err := statsRecorder.Load(dataPath); err != nil {
		log.Printf("Failed to load stats from disk: %v", err)
	} else {
		log.Printf("Stats loaded successfully from disk")
	}
	upstreamAddresses := make([]string, 0, len(config.Upstreams))
	for _, up := range config.Upstreams {
		upstreamAddresses = append(upstreamAddresses, up.Address)
	}
	statsRecorder.RetainUpstreams(upstreamAddresses)

	// 更新 upstreams 的 logger 为正式的 logger
	for i := 0; i < len(config.Bootstrap); i++ {
		config.Bootstrap[i].SetLogger(debugLogger)
	}
	for i := 0; i < len(config.Upstreams); i++ {
		config.Upstreams[i].SetLogger(debugLogger)
	}

	upstreamHandler := handler.NewHandler(config.BuiltInCache, config.Upstreams, dataPath, debugLogger, statsRecorder)
	if err := upstreamHandler.SetMaxConcurrentQueries(config.MaxConcurrentQueries); err != nil {
		panic(err)
	}
	if err := upstreamHandler.SetCustomRecords(config.CustomRecords); err != nil {
		panic(err)
	}
	if err := upstreamHandler.SetCacheMaxTTL(time.Duration(config.CacheMaxTTL) * time.Second); err != nil {
		panic(err)
	}
	bootstrapHandler := upstreamHandler.NewBootstrapHandler(config.Bootstrap)

	for i := 0; i < len(config.Upstreams); i++ {
		config.Upstreams[i].InitConnectionPool(bootstrapHandler.LookupFamily)
	}

	server := &dns.Server{PacketConn: packetConn}
	serverTCP := &dns.Server{Listener: streamListener}

	var filterManager *filter.Manager
	if len(config.FilterLists) > 0 {
		var err error
		filterManager, err = filter.NewManager(dataPath, config.FilterLists, nil)
		if err != nil {
			panic(err)
		}
		if err := filterManager.LoadInitial(); err != nil {
			log.Printf("过滤名单初始加载失败（将保留可用的缓存并后台重试）: %v", err)
		}
		upstreamHandler.SetFilter(filterManager)
		snapshot := filterManager.Snapshot()
		log.Printf("过滤名单已加载: %d 条规则, %d 条不支持的规则已跳过", snapshot.Rules, snapshot.Unsupported)
	}
	upstreamLists, err := loadMatchLists(dataPath, config.Upstreams)
	if err != nil {
		log.Fatalf("上游域名列表配置无效: %v", err)
	}
	dns.HandleFunc(".", upstreamHandler.HandleRequest)

	// Setup graceful shutdown
	defer func() {
		// 保存统计数据
		log.Printf("Saving stats before shutdown...")
		if err := statsRecorder.Save(dataPath); err != nil {
			log.Printf("Error saving stats: %v", err)
		} else {
			log.Printf("Stats saved successfully")
		}

		// 关闭缓存
		_ = bootstrapHandler.Close()
		if err := upstreamHandler.Close(); err != nil {
			log.Printf("Error closing cache: %v", err)
		}
	}()

	log.Println("==== DNS Server ====")
	log.Println("端口:", config.ServeAddr)
	log.Println("查询: 最快有效应答；ECS:", config.ECS)
	log.Println("数据:", dataPath)
	if config.BuiltInCache {
		log.Println("启用 BadgerDB 持久缓存 + 有界内存热缓存（2048 条 / 约 8 MiB；非进程内存硬上限）")
	} else {
		log.Println("禁用缓存")
	}

	log.Println("版本:", version)

	// 更新通道：定时器和面板的“安装更新”都向它发信号
	checkUpdateCh := make(chan struct{}, 1)
	releases, err := updater.New("naiba/nbdns", "")
	if err != nil {
		log.Fatalf("初始化更新器失败: %v", err)
	}

	// 启动 Web 服务（监控面板 + DoH + pprof）。面板与 pprof 经 web.Protect 防护，
	// DoH 由客户端直接访问且有自己的认证，不受面板 Host 白名单限制。
	webServerHandler := http.NewServeMux()
	dashboardHandler := http.NewServeMux()

	// 注册监控面板路由
	webHandler := web.NewHandler(statsRecorder, version, checkUpdateCh, debugLogger)
	if filterManager != nil {
		webHandler.SetFilterStatus(filterManager.Snapshot)
	}
	webHandler.SetECSBlackholeStatus(config.ECSBlackholeFallbackStatus)
	webHandler.SetMatchListStatus(upstreamLists.Snapshot)
	webHandler.SetDiagnoser(upstreamHandler.Diagnose)
	webHandler.SetUpdateStatus(updateProgress.status)
	if version != "" { // 开发构建没有可比较的版本
		webHandler.SetLatestVersion(func() (string, bool, error) {
			latest, found, err := releases.Latest()
			if err != nil || !found {
				return "", false, err
			}
			return latest.String(), latest.GT(semver.MustParse(version)), nil
		})
	}
	if config.ClientNameServer != "" {
		webHandler.SetClientNameResolver(web.NewClientNameResolver(config.ClientNameServer))
	}
	webHandler.RegisterRoutes(dashboardHandler)
	updateContext, cancelFilterUpdates := context.WithCancel(context.Background())
	defer cancelFilterUpdates()
	upstreamLists.Run(updateContext, time.Duration(config.FilterUpdateIntervalHours)*time.Hour)
	if filterManager != nil {
		interval := time.Duration(config.FilterUpdateIntervalHours) * time.Hour
		go filterManager.Run(updateContext, interval, func(err error) {
			if err != nil {
				log.Printf("过滤名单更新失败（继续使用缓存）: %v", err)
			} else {
				state := filterManager.Snapshot()
				log.Printf("过滤名单更新成功: %d 条规则, %d 条不支持的规则", state.Rules, state.Unsupported)
			}
		})
	}

	// 如果启用 DoH，注册 DoH 路由
	if config.DohServer != nil {
		dohServer := doh.NewServer(config.DohServer.Username, config.DohServer.Password, upstreamHandler.HandleDnsMsg, statsRecorder)
		dohServer.RegisterRoutes(webServerHandler)
		log.Printf("DoH 服务: http://%s/dns-query", config.WebAddr)
	}

	// 如果启用 profiling，注册 pprof 路由
	if config.Profiling {
		dashboardHandler.HandleFunc("/debug/", http.DefaultServeMux.ServeHTTP)
		log.Printf("性能分析: http://%s/debug/pprof/", config.WebAddr)
	}

	access := web.AccessOptions{AllowedHosts: config.WebAllowedHosts}
	if config.WebAuth != nil {
		access.Username, access.Password = config.WebAuth.Username, config.WebAuth.Password
	}
	webServerHandler.Handle("/", web.Protect(dashboardHandler, access))

	go func() {
		// 面板端口冲突不影响 DNS 服务，但不能静默失败。
		if err := http.ListenAndServe(config.WebAddr, webServerHandler); err != nil {
			log.Printf("监控面板监听失败: %v", err)
		}
	}()
	log.Printf("监控面板: http://%s/", config.WebAddr)

	// 定时保存统计数据（使用配置的间隔）
	statsSaveTicker := time.NewTicker(time.Duration(config.StatsSaveInterval) * time.Minute)
	defer statsSaveTicker.Stop()

	go func() {
		for range statsSaveTicker.C {
			if err := statsRecorder.Save(dataPath); err != nil {
				// Not debug-only: a persistently failing save must be visible.
				log.Printf("Failed to save stats to disk: %v", err)
			} else {
				debugLogger.Printf("Stats saved successfully to disk")
			}
		}
	}()

	stopCh := make(chan error)

	// 启动后台更新检查
	go checkUpdate(releases, checkUpdateCh, stopCh, debugLogger)

	// 定时触发更新检查（生产者1：定时器）。"auto_update": false 时只保留面板手动安装。
	if version == "" || !config.AutoUpdateEnabled() {
		log.Println("自动更新: 关闭")
	} else {
		go func() {
			// 启动时立即检查一次
			select {
			case checkUpdateCh <- struct{}{}:
			default:
			}

			// 定时检查
			ticker := time.NewTicker(time.Duration(40+rand.Intn(20)) * time.Minute)
			defer ticker.Stop()
			for range ticker.C {
				select {
				case checkUpdateCh <- struct{}{}:
				default:
					// 如果通道已满，跳过本次
				}
			}
		}()
	}

	go func() {
		stopCh <- server.ActivateAndServe()
	}()
	go func() {
		stopCh <- serverTCP.ActivateAndServe()
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		log.Println("Shutting down...")
		stopCh <- errors.New("shutdown signal received")
	}()

	log.Printf("server stopped: %+v", <-stopCh)
}

// updateOutcome is what the dashboard learns about update attempts.
type updateOutcome struct {
	mu        sync.Mutex
	attempts  uint64
	lastError string
}

func (o *updateOutcome) finish(err error) {
	o.mu.Lock()
	o.attempts++
	o.lastError = ""
	if err != nil {
		o.lastError = err.Error()
	}
	o.mu.Unlock()
}

func (o *updateOutcome) status() (uint64, string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.attempts, o.lastError
}

var updateProgress updateOutcome

// checkUpdate installs a newer release each time checkCh fires, then stops the
// server so the service manager restarts it with the new binary.
func checkUpdate(releases *updater.Updater, checkCh <-chan struct{}, stopCh chan<- error, debugLogger logger.Logger) {
	ver := version
	if ver == "" {
		ver = "0.0.0"
	}
	current := semver.MustParse(ver)
	lastError := ""
	for range checkCh {
		path, err := os.Executable()
		if err == nil {
			path, err = filepath.EvalSymlinks(path)
		}
		var installed semver.Version
		var updated bool
		if err == nil {
			installed, updated, err = releases.Apply(current, path)
		}
		if err != nil || !updated {
			// A successful install is reported by the restart with a new version;
			// counting it here would let the dashboard read "nothing installed"
			// during shutdown.
			updateProgress.finish(err)
		}
		if err != nil {
			// Not debug-only: a release failing verification must be visible. Logged
			// once per distinct error so an offline router does not fill the log.
			if message := err.Error(); message != lastError {
				lastError = message
				log.Printf("更新失败: %v", err)
			}
			continue
		}
		lastError = ""
		if !updated {
			debugLogger.Printf("No update available, current version: %s", current)
			continue
		}
		log.Printf("Updated to version: %s", installed)
		stopCh <- errors.New("Server upgraded to " + installed.String())
		return
	}
}

func detectDataPath() string {
	ex, err := os.Executable()
	if err != nil {
		panic(err)
	}
	pwd, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	pathList := []string{filepath.Dir(ex), pwd}

	for _, path := range pathList {
		if f, err := os.Stat(filepath.Join(path, "data", "config.json")); err == nil && !f.IsDir() {
			return filepath.Join(path, "data") + string(os.PathSeparator)
		}
	}

	panic("没有检测到配置 data/config.json")
}
