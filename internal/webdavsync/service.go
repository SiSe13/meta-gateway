package webdavsync

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/lan/meta-gateway/internal/crypto"
	"github.com/lan/meta-gateway/internal/exchange"
)

const (
	SourceManual    = "manual"
	SourceScheduled = "scheduled"
	StatusSuccess   = "success"
	StatusFailed    = "failed"
	StatusSkipped   = "skipped"
)

// notConfiguredMessage is reported when a direction has no complete connection.
const notConfiguredMessage = "configure this direction's WebDAV URL, username, and password in Admin (or WEBDAV_* env)"

// Sync directions separate one-time AAH migration from this gateway's cloud backup.
const (
	DirectionDownload     = "download"
	DirectionUpload       = "upload"
	DirectionBackupImport = "backup_import"
)

// Config is the effective runtime WebDAV sync settings.
// Source order: Admin DB settings (if any) then process env.
// URL/Username/Password/BackupPassword are for one-time AAH migration; Upload*
// are shared by native cloud backup export and manual restore.
type Config struct {
	Enabled       bool
	UploadEnabled bool
	URL           string
	Username      string
	Password      string
	// BackupPassword decrypts an imported backup and encrypts an uploaded one.
	BackupPassword       string
	UploadURL            string
	UploadUsername       string
	UploadPassword       string
	UploadBackupPassword string
	CronExpr             string
	DownloadCron         string
	UploadCron           string
	MaxBytes             int64
}

// Connection is one direction's WebDAV endpoint plus its credentials.
type Connection struct {
	URL            string
	Username       string
	Password       string
	BackupPassword string
}

// importConnection returns the download/import direction connection.
func (cfg Config) importConnection() Connection {
	return Connection{URL: cfg.URL, Username: cfg.Username, Password: cfg.Password, BackupPassword: cfg.BackupPassword}
}

// uploadConnection returns the native backup upload direction connection. It
// never falls back to the import connection: an empty address means the upload
// direction is not configured.
func (cfg Config) uploadConnection() Connection {
	return Connection{
		URL:            cfg.UploadURL,
		Username:       cfg.UploadUsername,
		Password:       cfg.UploadPassword,
		BackupPassword: cfg.UploadBackupPassword,
	}
}

// connectionFor resolves the connection backing a sync direction.
func (cfg Config) connectionFor(direction string) Connection {
	if direction == DirectionUpload || direction == DirectionBackupImport {
		return cfg.uploadConnection()
	}
	return cfg.importConnection()
}

// complete reports whether the connection can actually reach a drive: URL,
// username, and login password all present.
func (c Connection) complete() bool {
	return strings.TrimSpace(c.URL) != "" &&
		strings.TrimSpace(c.Username) != "" &&
		strings.TrimSpace(c.Password) != ""
}

// effectiveDownloadCron / effectiveUploadCron resolve the per-direction
// schedule, falling back to the legacy shared CronExpr (env bootstrap).
func (cfg Config) effectiveDownloadCron() string {
	if c := strings.TrimSpace(cfg.DownloadCron); c != "" {
		return c
	}
	if c := strings.TrimSpace(cfg.CronExpr); c != "" {
		return c
	}
	return "0 */6 * * *"
}

func (cfg Config) effectiveUploadCron() string {
	if c := strings.TrimSpace(cfg.UploadCron); c != "" {
		return c
	}
	if c := strings.TrimSpace(cfg.CronExpr); c != "" {
		return c
	}
	return "0 */6 * * *"
}

// Importer is the exchange import surface used after download/decrypt.
type Importer interface {
	ImportWithOptions(ctx context.Context, data []byte, opts exchange.ImportOptions) (*exchange.ImportResult, error)
}

// Exporter builds the native Meta Gateway exchange backup for upload.
type Exporter interface {
	Export(ctx context.Context, request exchange.ExportRequest) (*exchange.Envelope, error)
}

// Sync modes for manual / scheduled WebDAV import.
const (
	SyncModeIncremental = "incremental"
	SyncModeReplace     = "replace"
)

// UploadResult is the redacted outcome of the native backup upload phase.
type UploadResult struct {
	Status    string `json:"status"`
	TargetURL string `json:"target_url,omitempty"`
	Bytes     int    `json:"bytes,omitempty"`
	Encrypted bool   `json:"encrypted,omitempty"`
	Category  string `json:"category,omitempty"`
	Message   string `json:"message,omitempty"`
}

// SyncResult is a redacted outcome for admin API and last-status.
type SyncResult struct {
	Status    string                 `json:"status"`
	Direction string                 `json:"direction,omitempty"`
	Source    string                 `json:"source"`
	FetchedAt time.Time              `json:"fetched_at"`
	TargetURL string                 `json:"target_url,omitempty"`
	Bytes     int                    `json:"bytes,omitempty"`
	Encrypted bool                   `json:"encrypted,omitempty"`
	Category  string                 `json:"category,omitempty"`
	Message   string                 `json:"message,omitempty"`
	Import    *exchange.ImportResult `json:"import,omitempty"`
	Upload    *UploadResult          `json:"upload,omitempty"`
	LatencyMS int64                  `json:"latency_ms,omitempty"`
}

// StatusView is returned by GET /admin/webdav/status.
type StatusView struct {
	Configured              bool        `json:"configured"`
	DownloadConfigured      bool        `json:"download_configured"`
	UploadConfigured        bool        `json:"upload_configured"`
	SchedulerArmed          bool        `json:"scheduler_armed"`
	DownloadSchedulerArmed  bool        `json:"download_scheduler_armed"`
	UploadSchedulerArmed    bool        `json:"upload_scheduler_armed"`
	TargetURL               string      `json:"target_url,omitempty"`
	UploadTargetURL         string      `json:"upload_target_url,omitempty"`
	Last                    *SyncResult `json:"last,omitempty"`
	LastDownload            *SyncResult `json:"last_download,omitempty"`
	LastUpload              *SyncResult `json:"last_upload,omitempty"`
	LastBackupImport        *SyncResult `json:"last_backup_import,omitempty"`
	InProgress              bool        `json:"in_progress"`
	Source                  string      `json:"source,omitempty"`
	Enabled                 bool        `json:"enabled"`
	UploadEnabled           bool        `json:"upload_enabled"`
	URL                     string      `json:"url,omitempty"`
	Username                string      `json:"username,omitempty"`
	HasPassword             bool        `json:"has_password"`
	HasBackupPassword       bool        `json:"has_backup_password"`
	UploadURL               string      `json:"upload_url,omitempty"`
	UploadUsername          string      `json:"upload_username,omitempty"`
	HasUploadPassword       bool        `json:"has_upload_password"`
	HasUploadBackupPassword bool        `json:"has_upload_backup_password"`
	CronExpr                string      `json:"cron,omitempty"`
	DownloadCron            string      `json:"download_cron,omitempty"`
	UploadCron              string      `json:"upload_cron,omitempty"`
}

// Service imports external AAH backups and exports/restores this gateway's cloud backup.
type Service struct {
	env        Config
	cfg        Config
	cfgMu      sync.RWMutex
	client     *Client
	importer   Importer
	exporter   Exporter
	settings   SettingsStore
	enc        *crypto.Encrypter
	now        func() time.Time
	settingsMu sync.Mutex

	runMu             sync.Mutex
	running           bool
	statusMu          sync.RWMutex
	last              *SyncResult
	lastDownload      *SyncResult
	lastUpload        *SyncResult
	lastBackupImport  *SyncResult
	schedulerState    bool
	schedulerDownload *Scheduler
	schedulerUpload   *Scheduler
}

// NewService wires a read-only WebDAV pull service (env-only, tests).
func NewService(cfg Config, client *Client, importer Importer) *Service {
	return NewServiceWithSettings(cfg, client, importer, nil, nil)
}

// NewServiceWithSettings wires env bootstrap plus optional durable Admin settings.
func NewServiceWithSettings(env Config, client *Client, importer Importer, settings SettingsStore, enc *crypto.Encrypter) *Service {
	if client == nil {
		client = &Client{}
	}
	if env.MaxBytes <= 0 {
		env.MaxBytes = 10 << 20
	}
	if env.CronExpr == "" {
		env.CronExpr = "0 */6 * * *"
	}
	if client.maxBytes() <= 0 {
		client.setMaxBytes(env.MaxBytes)
	}
	service := &Service{
		env:      env,
		cfg:      env,
		client:   client,
		importer: importer,
		settings: settings,
		enc:      enc,
		now:      time.Now,
	}
	service.reloadRuntimeFromDB()
	return service
}

// SetExporter wires the exchange export surface used to build native cloud backups.
func (s *Service) SetExporter(ex Exporter) {
	if s == nil {
		return
	}
	s.exporter = ex
}

// AttachScheduler connects durable settings to the download scheduler only
// (tests / minimal wiring). The scheduler stays alive while disarmed so a
// later Admin update applies without a process restart.
func (s *Service) AttachScheduler(scheduler *Scheduler) error {
	return s.AttachSchedulers(scheduler, nil)
}

// AttachSchedulers connects the per-direction schedulers to durable settings.
func (s *Service) AttachSchedulers(download, upload *Scheduler) error {
	if s == nil {
		return nil
	}
	s.statusMu.Lock()
	s.schedulerDownload = download
	s.schedulerUpload = upload
	s.statusMu.Unlock()
	return s.applySchedulers()
}

func (s *Service) applySchedulers() error {
	s.statusMu.RLock()
	downloadScheduler := s.schedulerDownload
	uploadScheduler := s.schedulerUpload
	s.statusMu.RUnlock()
	if downloadScheduler == nil && uploadScheduler == nil {
		s.statusMu.Lock()
		s.schedulerState = false
		s.statusMu.Unlock()
		return nil
	}
	cfg := s.runtimeConfig()
	if downloadScheduler != nil {
		if err := downloadScheduler.SetSchedule("off", false); err != nil {
			s.refreshSchedulerState()
			return err
		}
		if err := downloadScheduler.Start(); err != nil {
			return err
		}
	}
	if uploadScheduler != nil {
		armed := cfg.UploadEnabled && configuredDirection(cfg, DirectionUpload) && cfg.effectiveUploadCron() != "off"
		if err := uploadScheduler.SetSchedule(cfg.effectiveUploadCron(), armed); err != nil {
			s.refreshSchedulerState()
			return err
		}
		if err := uploadScheduler.Start(); err != nil {
			return err
		}
	}
	s.refreshSchedulerState()
	return nil
}

func (s *Service) refreshSchedulerState() {
	s.statusMu.RLock()
	downloadScheduler := s.schedulerDownload
	uploadScheduler := s.schedulerUpload
	s.statusMu.RUnlock()
	armed := (downloadScheduler != nil && downloadScheduler.Armed()) ||
		(uploadScheduler != nil && uploadScheduler.Armed())
	s.statusMu.Lock()
	s.schedulerState = armed
	s.statusMu.Unlock()
}

func (s *Service) Configured() bool {
	if s == nil {
		return false
	}
	cfg := s.runtimeConfig()
	return configured(cfg)
}

func (s *Service) runtimeConfig() Config {
	if s == nil {
		return Config{}
	}
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.cfg
}

func (s *Service) Status() StatusView {
	if s == nil {
		return StatusView{}
	}
	viewSettings, _ := s.SettingsView()
	s.statusMu.RLock()
	last := s.last
	lastDownload := s.lastDownload
	lastUpload := s.lastUpload
	lastBackupImport := s.lastBackupImport
	s.statusMu.RUnlock()
	view := StatusView{InProgress: s.runningSnapshot()}
	if viewSettings != nil {
		view.Configured = viewSettings.Configured
		view.DownloadConfigured = viewSettings.DownloadConfigured
		view.UploadConfigured = viewSettings.UploadConfigured
		view.SchedulerArmed = viewSettings.SchedulerArmed
		view.DownloadSchedulerArmed = viewSettings.DownloadSchedulerArmed
		view.UploadSchedulerArmed = viewSettings.UploadSchedulerArmed
		view.TargetURL = viewSettings.TargetURL
		view.UploadTargetURL = viewSettings.UploadTargetURL
		view.Source = viewSettings.Source
		view.Enabled = viewSettings.Enabled
		view.UploadEnabled = viewSettings.UploadEnabled
		view.URL = viewSettings.URL
		view.Username = viewSettings.Username
		view.HasPassword = viewSettings.HasPassword
		view.HasBackupPassword = viewSettings.HasBackupPassword
		view.UploadURL = viewSettings.UploadURL
		view.UploadUsername = viewSettings.UploadUsername
		view.HasUploadPassword = viewSettings.HasUploadPassword
		view.HasUploadBackupPassword = viewSettings.HasUploadBackupPassword
		view.CronExpr = viewSettings.CronExpr
		view.DownloadCron = viewSettings.DownloadCron
		view.UploadCron = viewSettings.UploadCron
	}
	if last != nil {
		copyResult := *last
		view.Last = &copyResult
	}
	if lastDownload != nil {
		copyResult := *lastDownload
		view.LastDownload = &copyResult
	}
	if lastUpload != nil {
		copyResult := *lastUpload
		view.LastUpload = &copyResult
	}
	if lastBackupImport != nil {
		copyResult := *lastBackupImport
		view.LastBackupImport = &copyResult
	}
	return view
}

func (s *Service) runningSnapshot() bool {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	return s.running
}

// TestConnection 检查对应网盘文件或上传目录是否可用，不导入也不上传。
func (s *Service) TestConnection(ctx context.Context, direction string) (*SyncResult, error) {
	if direction == "" {
		direction = DirectionDownload
	}
	result := &SyncResult{Source: SourceManual, FetchedAt: s.now().UTC(), Status: StatusFailed, Direction: direction}
	cfg := s.runtimeConfig()
	conn := cfg.connectionFor(direction)
	if !conn.complete() {
		result.Category = CategoryConfigIncomplete
		result.Message = notConfiguredMessage
		s.remember(result)
		return result, Error{Category: result.Category, Message: result.Message}
	}
	if direction == DirectionUpload {
		return s.testUploadTarget(ctx, result, conn)
	}

	targetURL, err := importTargetURL(conn.URL, direction)
	if err != nil {
		var syncErr Error
		if errors.As(err, &syncErr) {
			result.Category = syncErr.Category
			result.Message = syncErr.Message
		} else {
			result.Category = CategoryValidation
			result.Message = "invalid webdav url"
		}
		s.remember(result)
		return result, Error{Category: result.Category, Message: result.Message}
	}
	started := s.now()
	result.TargetURL = RedactedURL(targetURL)
	body, err := s.client.Download(ctx, targetURL, conn.Username, conn.Password)
	result.LatencyMS = time.Since(started).Milliseconds()
	if err != nil {
		var syncErr Error
		if errors.As(err, &syncErr) {
			result.Category = syncErr.Category
			result.Message = syncErr.Message
		} else {
			result.Category = CategoryUpstream
			result.Message = "webdav download failed"
		}
		s.remember(result)
		return result, Error{Category: result.Category, Message: result.Message}
	}
	result.Bytes = len(body)
	if envelope, ok := TryParseEncryptedEnvelope(body); ok {
		result.Encrypted = true
		decryptPassword := strings.TrimSpace(conn.BackupPassword)
		if decryptPassword == "" {
			decryptPassword = strings.TrimSpace(conn.Password)
		}
		if _, decryptErr := DecryptEnvelope(envelope, decryptPassword); decryptErr != nil {
			result.Category = CategoryDecryptFailed
			result.Message = "backup unlock password required (not the WebDAV login password)"
			s.remember(result)
			return result, Error{Category: result.Category, Message: result.Message}
		}
	}
	result.Status = StatusSuccess
	result.Message = "webdav backup reachable"
	s.remember(result)
	return result, nil
}

// Sync executes one direction. mode (incremental/replace) applies to download.
func (s *Service) Sync(ctx context.Context, source, mode, direction string) (*SyncResult, error) {
	if source == "" {
		source = SourceManual
	}
	switch direction {
	case "", DirectionDownload:
		return s.runImport(ctx, source, mode, DirectionDownload)
	case DirectionUpload:
		return s.runUpload(ctx, source)
	case DirectionBackupImport:
		return s.runBackupImport(ctx, source, mode)
	default:
		result := &SyncResult{Source: source, FetchedAt: s.now().UTC(), Status: StatusFailed, Direction: direction}
		result.Category = CategoryValidation
		result.Message = "direction must be download or upload"
		s.remember(result)
		return result, Error{Category: result.Category, Message: result.Message}
	}
}

// RunScheduled serves legacy AAH import schedules; Admin no longer arms this scheduler.
func (s *Service) RunScheduled(ctx context.Context) (*SyncResult, error) {
	if !s.runtimeConfig().Enabled {
		result := &SyncResult{
			Status: StatusSkipped, Direction: DirectionDownload, Source: SourceScheduled,
			FetchedAt: s.now().UTC(),
			Message:   "scheduled webdav import disabled",
		}
		s.remember(result)
		return result, nil
	}
	return s.runImport(ctx, SourceScheduled, SyncModeIncremental, DirectionDownload)
}

// RunScheduledUpload implements the upload scheduler runner contract.
func (s *Service) RunScheduledUpload(ctx context.Context) (*SyncResult, error) {
	if !s.runtimeConfig().UploadEnabled {
		result := &SyncResult{
			Status: StatusSkipped, Direction: DirectionUpload, Source: SourceScheduled,
			FetchedAt: s.now().UTC(),
			Message:   "scheduled webdav upload disabled",
		}
		s.remember(result)
		return result, nil
	}
	return s.runUpload(ctx, SourceScheduled)
}

// DownloadRunner / UploadRunner adapt the service to the Scheduler contract.
func DownloadRunner(svc *Service) ScheduledRunner { return downloadRunner{svc} }
func UploadRunner(svc *Service) ScheduledRunner   { return uploadRunner{svc} }

type downloadRunner struct{ svc *Service }

func (r downloadRunner) RunScheduled(ctx context.Context) (*SyncResult, error) {
	return r.svc.RunScheduled(ctx)
}

type uploadRunner struct{ svc *Service }

func (r uploadRunner) RunScheduled(ctx context.Context) (*SyncResult, error) {
	return r.svc.RunScheduledUpload(ctx)
}

// beginRun serializes directions against one shared run slot and seeds the
// result envelope. A busy slot returns (result, err) with release nil.
func (s *Service) beginRun(source, direction string) (*SyncResult, func(), error) {
	if s == nil {
		return nil, nil, Error{Category: CategoryInternal, Message: "service unavailable"}
	}
	s.runMu.Lock()
	if s.running {
		s.runMu.Unlock()
		result := &SyncResult{
			Status:    StatusSkipped,
			Direction: direction,
			Source:    source,
			FetchedAt: s.now().UTC(),
			Category:  CategoryBusy,
			Message:   "another webdav sync is already running",
		}
		return result, nil, Error{Category: CategoryBusy, Message: result.Message}
	}
	s.running = true
	s.runMu.Unlock()
	result := &SyncResult{Source: source, Direction: direction, FetchedAt: s.now().UTC(), Status: StatusFailed}
	release := func() {
		s.runMu.Lock()
		s.running = false
		s.runMu.Unlock()
	}
	return result, release, nil
}

// runBackupImport 使用云备份同步共用的 WebDAV 连接导入本机备份。
func (s *Service) runBackupImport(ctx context.Context, source, mode string) (*SyncResult, error) {
	return s.runImport(ctx, source, mode, DirectionBackupImport)
}

// runImport 从网盘读取兼容备份，并按指定模式导入。
func (s *Service) runImport(ctx context.Context, source, mode, direction string) (*SyncResult, error) {
	result, release, busyErr := s.beginRun(source, direction)
	if busyErr != nil {
		return result, busyErr
	}
	defer release()

	started := s.now()
	cfg := s.runtimeConfig()
	conn := cfg.connectionFor(direction)
	if !conn.complete() {
		result.Category = CategoryConfigIncomplete
		result.Message = notConfiguredMessage
		s.remember(result)
		return result, Error{Category: result.Category, Message: result.Message}
	}
	importMode := strings.ToLower(strings.TrimSpace(mode))
	if importMode == "" {
		importMode = SyncModeIncremental
	}
	if importMode != SyncModeIncremental && importMode != SyncModeReplace {
		result.Category = CategoryValidation
		result.Message = "sync mode must be incremental or replace"
		s.remember(result)
		return result, Error{Category: result.Category, Message: result.Message}
	}

	targetURL, err := importTargetURL(conn.URL, direction)
	if err != nil {
		var syncErr Error
		if errors.As(err, &syncErr) {
			result.Category = syncErr.Category
			result.Message = syncErr.Message
		} else {
			result.Category = CategoryValidation
			result.Message = "invalid webdav url"
		}
		s.remember(result)
		return result, Error{Category: result.Category, Message: result.Message}
	}
	result.TargetURL = RedactedURL(targetURL)
	body, err := s.client.Download(ctx, targetURL, conn.Username, conn.Password)
	result.LatencyMS = time.Since(started).Milliseconds()
	if err != nil {
		var syncErr Error
		if errors.As(err, &syncErr) {
			result.Category = syncErr.Category
			result.Message = syncErr.Message
		} else {
			result.Category = CategoryUpstream
			result.Message = "webdav download failed"
		}
		s.remember(result)
		return result, Error{Category: result.Category, Message: result.Message}
	}
	result.Bytes = len(body)

	plaintext := body
	if envelope, ok := TryParseEncryptedEnvelope(body); ok {
		result.Encrypted = true
		decryptPassword := strings.TrimSpace(conn.BackupPassword)
		// Many operators only fill the WebDAV login password. When no dedicated
		// backup unlock password is stored, try the login password once.
		if decryptPassword == "" {
			decryptPassword = strings.TrimSpace(conn.Password)
		}
		decrypted, decryptErr := DecryptEnvelope(envelope, decryptPassword)
		if decryptErr != nil && strings.TrimSpace(conn.BackupPassword) == "" && strings.TrimSpace(conn.Password) != "" {
			// Login password was tried as unlock password and failed — ask for the real unlock password.
			decryptErr = Error{
				Category: CategoryDecryptFailed,
				Message:  "backup unlock password required (not the WebDAV login password)",
			}
		}
		if decryptErr != nil {
			var syncErr Error
			if errors.As(decryptErr, &syncErr) {
				result.Category = syncErr.Category
				result.Message = syncErr.Message
				if syncErr.Message == "backup password required" {
					result.Message = "backup unlock password required (not the WebDAV login password)"
				}
			} else {
				result.Category = CategoryDecryptFailed
				result.Message = "decrypt failed"
			}
			s.remember(result)
			return result, Error{Category: result.Category, Message: result.Message}
		}
		plaintext = decrypted
		result.Bytes = len(plaintext)
	}

	if s.importer == nil {
		result.Category = CategoryInternal
		result.Message = "import service unavailable"
		s.remember(result)
		return result, Error{Category: result.Category, Message: result.Message}
	}
	var importErr error
	var importResult *exchange.ImportResult
	if importMode == SyncModeReplace {
		importResult, importErr = s.importer.ImportWithOptions(ctx, plaintext, exchange.ImportOptions{Mode: exchange.ImportModeReplace})
	} else {
		importResult, importErr = s.importer.ImportWithOptions(ctx, plaintext, exchange.ImportOptions{Mode: exchange.ImportModeIncremental})
	}
	if importErr != nil {
		result.Category = CategoryImportFailed
		result.Message = "backup import failed"
		var exchangeErr *exchange.Error
		if errors.As(importErr, &exchangeErr) && exchangeErr != nil {
			switch exchangeErr.Kind {
			case exchange.ErrorValidation, exchange.ErrorUnsupported:
				result.Category = CategoryInvalidBackup
				result.Message = "backup is not a supported import document"
			case exchange.ErrorNoEntries:
				// Recognized backup, nothing importable inside it. Blaming the
				// format here sent operators looking for the wrong file.
				result.Category = CategoryInvalidBackup
				result.Message = "backup holds no importable credentials"
			case exchange.ErrorConflict:
				result.Category = CategoryImportFailed
				result.Message = "import identity conflict"
			}
		}
		s.remember(result)
		return result, Error{Category: result.Category, Message: result.Message}
	}
	result.Import = importResult
	result.Status = StatusSuccess
	if importMode == SyncModeReplace {
		result.Message = "webdav backup imported (full replace)"
	} else {
		result.Message = "webdav backup imported (incremental)"
	}
	s.remember(result)
	return result, nil
}

func (s *Service) runUpload(ctx context.Context, source string) (*SyncResult, error) {
	result, release, busyErr := s.beginRun(source, DirectionUpload)
	if busyErr != nil {
		return result, busyErr
	}
	defer release()

	started := s.now()
	cfg := s.runtimeConfig()
	conn := cfg.uploadConnection()
	if !conn.complete() {
		result.Category = CategoryConfigIncomplete
		result.Message = notConfiguredMessage
		s.remember(result)
		return result, Error{Category: result.Category, Message: result.Message}
	}
	if source == SourceScheduled && !cfg.UploadEnabled {
		result.Status = StatusSkipped
		result.Message = "webdav upload disabled"
		s.remember(result)
		return result, nil
	}

	up := s.upload(ctx, conn)
	result.LatencyMS = time.Since(started).Milliseconds()
	result.Status = up.Status
	result.TargetURL = up.TargetURL
	result.Bytes = up.Bytes
	result.Encrypted = up.Encrypted
	result.Category = up.Category
	result.Message = up.Message
	if up.Status == StatusSuccess && result.Message == "" {
		result.Message = "webdav backup uploaded"
	}
	result.Upload = up
	s.remember(result)
	if up.Status == StatusFailed {
		return result, Error{Category: up.Category, Message: up.Message}
	}
	return result, nil
}

// testUploadTarget probes the native backup target without writing anything:
// the address is reachable, or absent, which the first upload creates.
func (s *Service) testUploadTarget(ctx context.Context, result *SyncResult, conn Connection) (*SyncResult, error) {
	uploadURL, _, err := ResolveUploadTarget(conn.URL)
	if err != nil {
		var syncErr Error
		if errors.As(err, &syncErr) {
			result.Category = syncErr.Category
			result.Message = syncErr.Message
		} else {
			result.Category = CategoryValidation
			result.Message = "invalid webdav url"
		}
		s.remember(result)
		return result, Error{Category: result.Category, Message: result.Message}
	}
	result.TargetURL = RedactedURL(uploadURL)
	if err := s.client.Probe(ctx, conn.URL, conn.Username, conn.Password); err != nil {
		var syncErr Error
		if errors.As(err, &syncErr) {
			result.Category = syncErr.Category
			result.Message = syncErr.Message
		} else {
			result.Category = CategoryUpstream
			result.Message = "webdav connection test failed"
		}
		s.remember(result)
		return result, Error{Category: result.Category, Message: result.Message}
	}
	result.Status = StatusSuccess
	result.Message = "webdav reachable"
	s.remember(result)
	return result, nil
}

// upload builds the native Meta Gateway exchange backup and PUTs it to the
// drive addressed by the upload direction's own connection. Failures are
// reported in the UploadResult; the caller decides whether that fails the
// whole sync.
func (s *Service) upload(ctx context.Context, conn Connection) *UploadResult {
	result := &UploadResult{Status: StatusFailed}
	uploadURL, inPlace, err := ResolveUploadTarget(conn.URL)
	if err != nil {
		var syncErr Error
		if errors.As(err, &syncErr) {
			result.Category = syncErr.Category
			result.Message = syncErr.Message
		} else {
			result.Category = CategoryValidation
			result.Message = "invalid webdav url"
		}
		return result
	}
	result.TargetURL = RedactedURL(uploadURL)
	// An explicit .json file address uploads in place: verify the remote
	// document first so an AAH (or unknown) backup is never overwritten.
	if inPlace {
		body, dlErr := s.client.Download(ctx, uploadURL, conn.Username, conn.Password)
		switch {
		case dlErr == nil:
			if !isCanonicalDocument(body) {
				result.Status = StatusSkipped
				result.Message = "remote file is not a Meta Gateway exchange backup; upload skipped"
				return result
			}
		default:
			var syncErr Error
			if errors.As(dlErr, &syncErr) && syncErr.Category == CategoryNotFound {
				// Absent file — safe to create on upload.
			} else {
				result.Status = StatusSkipped
				result.Category = CategoryUpstream
				result.Message = "cannot verify remote file before upload"
				if errors.As(dlErr, &syncErr) {
					result.Category = syncErr.Category
					result.Message = "cannot verify remote file before upload: " + syncErr.Message
				}
				return result
			}
		}
	}
	if s.exporter == nil {
		result.Category = CategoryInternal
		result.Message = "export service unavailable"
		return result
	}
	envelope, err := s.exporter.Export(ctx, exchange.ExportRequest{IncludeSecrets: true})
	if err != nil {
		result.Category = CategoryImportFailed
		result.Message = "backup export failed"
		return result
	}
	// An empty backup would make every later download fail validation, so
	// skip instead of pushing it.
	if envelope == nil || len(envelope.Items) == 0 {
		result.Status = StatusSkipped
		result.Message = "no channels with credentials to back up"
		return result
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		result.Category = CategoryInternal
		result.Message = "backup serialize failed"
		return result
	}
	if password := strings.TrimSpace(conn.BackupPassword); password != "" {
		encrypted, encErr := EncryptEnvelope(data, password, envelopeUploadIterations)
		if encErr != nil {
			var syncErr Error
			result.Category = CategoryInternal
			result.Message = "encrypt backup failed"
			if errors.As(encErr, &syncErr) {
				result.Category = syncErr.Category
				result.Message = syncErr.Message
			}
			return result
		}
		data = encrypted
		result.Encrypted = true
	}
	result.Bytes = len(data)
	if err := s.client.Upload(ctx, uploadURL, conn.Username, conn.Password, data); err != nil {
		var syncErr Error
		if errors.As(err, &syncErr) {
			result.Category = syncErr.Category
			result.Message = syncErr.Message
		} else {
			result.Category = CategoryUpstream
			result.Message = "webdav upload failed"
		}
		return result
	}
	result.Status = StatusSuccess
	return result
}

func isCanonicalDocument(data []byte) bool {
	var probe struct {
		Format string `json:"format"`
	}
	if json.Unmarshal(data, &probe) != nil {
		return false
	}
	return probe.Format == exchange.Format
}

func (s *Service) remember(result *SyncResult) {
	if s == nil || result == nil {
		return
	}
	s.statusMu.Lock()
	copyResult := *result
	s.last = &copyResult
	if result.Direction == DirectionUpload {
		s.lastUpload = &copyResult
	} else if result.Direction == DirectionBackupImport {
		s.lastBackupImport = &copyResult
	} else {
		s.lastDownload = &copyResult
	}
	s.statusMu.Unlock()
}

// importTargetURL 为 AAH 迁移与原生云备份选择各自的远端文件路径。
func importTargetURL(raw, direction string) (string, error) {
	if direction == DirectionBackupImport {
		target, _, err := ResolveUploadTarget(raw)
		return target, err
	}
	return ResolveBackupURL(raw)
}
