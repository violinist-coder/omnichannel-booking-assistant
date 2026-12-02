// Package config loads and validates process configuration from the
// environment. Configuration is read once at startup and treated as immutable
// for the lifetime of the process.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Environment names a deployment target. Behaviour that differs between
// environments should branch on this rather than on ad-hoc environment
// variable checks scattered through the code.
type Environment string

const (
	EnvDevelopment Environment = "development"
	EnvStaging     Environment = "staging"
	EnvProduction  Environment = "production"
)

// Config holds everything the process needs to start. Every field is populated
// by Load; there are no optional-at-runtime lookups elsewhere in the codebase.
type Config struct {
	// Env is the deployment environment this process believes it is running in.
	Env Environment

	// Port is the TCP port the HTTP server listens on. Cloud Run injects PORT
	// into the container and expects the server to honour it.
	Port int

	// LogLevel is the minimum severity written to the structured logger.
	LogLevel slog.Level

	// ShutdownTimeout bounds how long in-flight requests may take to drain
	// after a termination signal before the process exits regardless.
	ShutdownTimeout time.Duration

	// PublicBaseURL is the externally reachable origin of this service, used
	// to tell messaging providers where to deliver webhooks. When empty, the
	// service serves its webhook endpoints but does not register them.
	PublicBaseURL string

	// BusinessName is what the assistant calls the business when it introduces
	// itself. Empty makes it speak generically rather than fail.
	BusinessName string

	// BusinessDescription is how the business describes itself, in its own
	// words. It shapes the assistant's tone and answers "what is this place",
	// which no list of services does.
	BusinessDescription string

	// BusinessProfile contains optional, customer-facing visit details used in
	// booking confirmations and reminders. Empty facts are omitted.
	BusinessProfile BusinessProfile

	Telegram      Telegram
	WhatsApp      WhatsApp
	Messenger     DirectMessaging
	Instagram     DirectMessaging
	Altegio       Altegio
	AI            AI
	Storage       Storage
	Reminders     Reminders
	Notifications Notifications
}

type Notifications struct {
	Enabled                bool
	WebhookSecret          string
	ActivatedAt            time.Time
	WhatsAppTemplates      map[string]string
	TelegramAccount        TelegramAccount
	BookingPermissionSince time.Time
	NativeLanguage         string
	SMS                    SMSGate
	SMSPermissionSince     time.Time
	ManualPermissionSince  time.Time
	ReviewRequestsSince    time.Time
}

// SMSGate credentials are supplied as one Secret Manager binding.
type SMSGate struct {
	Enabled    bool   `json:"-"`
	APIBaseURL string `json:"api_base_url"`
	Username   string `json:"username"`
	Password   string `json:"password"`
	DeviceID   string `json:"device_id"`
	SIMNumber  int    `json:"sim_number"`
}

type TelegramAccount struct {
	Enabled       bool   `json:"-"`
	AppID         int    `json:"app_id"`
	AppHash       string `json:"app_hash"`
	Phone         string `json:"phone"`
	Username      string `json:"username"`
	EncryptionKey []byte `json:"encryption_key"`
}

// LocalizedText is business-authored copy in each supported language. The
// application does not translate a missing value at runtime because doing so
// could change practical visit instructions.
type LocalizedText struct {
	English  string
	Armenian string
	Russian  string
}

// BusinessProfile configures factual contact and visit information. It is
// intentionally separate from BusinessDescription: these values are rendered
// verbatim after a real booking and must never be inferred from marketing copy.
type BusinessProfile struct {
	WebsiteURL   string
	BookingURL   string
	FacebookURL  string
	TelegramURL  string
	WhatsAppURL  string
	TikTokURL    string
	YouTubeURL   string
	Address      LocalizedText
	Phone        string
	Preparation  LocalizedText
	Amenities    LocalizedText
	InstagramURL string
	MapURL       string
	YandexMapURL string
	ParkingURL   string
}

// ReminderBackend names how delayed reminder work is scheduled.
type ReminderBackend string

const (
	RemindersDisabled   ReminderBackend = "disabled"
	RemindersMemory     ReminderBackend = "memory"
	RemindersCloudTasks ReminderBackend = "cloudtasks"
)

// Reminders configures delayed appointment notifications.
type Reminders struct {
	Backend             ReminderBackend
	LeadTime            time.Duration
	ProjectID           string
	Location            string
	Queue               string
	TargetURL           string
	Audience            string
	ServiceAccountEmail string
}

// Enabled reports whether reminders should be planned.
func (r Reminders) Enabled() bool { return r.Backend != RemindersDisabled }

// StorageBackend names where application state is kept.
type StorageBackend string

const (
	// StorageMemory keeps state in the process. It is lost on restart and not
	// shared between instances, so it is for local development and tests.
	StorageMemory StorageBackend = "memory"

	// StorageFirestore keeps state in Google Cloud Firestore.
	StorageFirestore StorageBackend = "firestore"
)

// Storage selects where conversations, customers and deduplication live.
type Storage struct {
	Backend StorageBackend

	// ProjectID is the Google Cloud project holding the Firestore database. The
	// deployment supplies it to Cloud Run; GOOGLE_CLOUD_PROJECT is accepted as
	// a conventional fallback in other Google-hosted environments.
	ProjectID string
}

// AI holds the language model settings. The assistant falls back to a fixed
// reply, rather than failing, when no key is set.
type AI struct {
	APIKey string

	// Model is the model identifier. It is configurable because model names
	// change faster than deployments do, so correcting one is a configuration
	// change rather than a release. Empty uses the adapter's default.
	Model              string
	TranscriptionModel string
	ReasoningEffort    string
	MaxOutputTokens    int

	// BaseURL overrides the API host, for exercising the assistant locally
	// against a stub and for routing through a proxy. Empty means the real API.
	BaseURL string
}

// Enabled reports whether a language model is configured.
func (a AI) Enabled() bool { return a.APIKey != "" }

// Altegio holds the credentials and settings for the scheduling system. It is
// disabled when the partner token is absent.
type Altegio struct {
	// PartnerToken identifies the integration and reaches the public booking
	// endpoints on its own.
	PartnerToken string

	// UserToken authorises access to the business's own data. Reading the
	// public catalogue works without it; anything about real appointments does
	// not.
	UserToken string

	// CompanyID is the Altegio location this deployment serves.
	CompanyID string

	// Location is the business's timezone. A customer saying "Friday at three"
	// means three o'clock where the salon is, and Altegio reports some times
	// without an offset, so this cannot be guessed.
	Location *time.Location

	// Currency labels the prices Altegio returns, which carry no currency of
	// their own.
	Currency string

	// BaseURL overrides the API host, for exercising the assistant locally
	// against a stub. Empty means the real API.
	BaseURL string
}

// Enabled reports whether the scheduling system is configured.
func (a Altegio) Enabled() bool { return a.PartnerToken != "" }

// Telegram holds the credentials for the Telegram channel. The channel is
// disabled, and its endpoint not served, when the bot token is absent.
type Telegram struct {
	BotToken string

	// WebhookSecret is echoed by Telegram in a header on every delivery. It is
	// the only thing distinguishing a genuine delivery from anyone on the
	// internet posting to the endpoint, so it is required whenever the channel
	// is enabled.
	WebhookSecret string

	// APIBaseURL overrides the Telegram API host. It exists so the channel can
	// be exercised locally against a stub, and so traffic can be routed through
	// an egress proxy. Empty means the real API.
	APIBaseURL string

	// StaffChatID is the chat the business is told about handovers in, usually
	// a group everyone on shift is in. Without it a customer asking for a
	// person changes a stored state and nobody ever learns they are waiting.
	StaffChatID string
}

// WhatsApp holds the credentials for the WhatsApp Cloud API. The channel is
// disabled, and its endpoint not served, when the access token is absent.
type WhatsApp struct {
	// Approved utility template names, with the six documented body parameters.
	ReminderTemplates map[string]string
	// AccessToken authorises sending. It belongs to the Meta app.
	AccessToken string

	// PhoneNumberID is the WhatsApp number messages are sent from.
	PhoneNumberID string

	// AppSecret signs every incoming delivery. It is the only thing
	// distinguishing a genuine webhook from anyone who found the URL, so it is
	// required whenever the channel is enabled.
	AppSecret string

	// VerifyToken is echoed back during subscription, proving to Meta that the
	// endpoint belongs to whoever configured the app.
	VerifyToken string

	// GraphVersion pins the API version. Meta retires versions on a schedule,
	// so moving to the next one is a configuration change, not a release.
	GraphVersion string
}

// Enabled reports whether the WhatsApp channel is configured.
func (w WhatsApp) Enabled() bool { return w.AccessToken != "" }

// validate reports every problem with the WhatsApp settings.
//
// An enabled channel without an app secret would be an unauthenticated public
// endpoint that anyone could post customer messages to, so it is refused rather
// than defaulted.
func (w WhatsApp) validate() []error {
	if !w.Enabled() {
		if w.PhoneNumberID != "" {
			return []error{errors.New(
				"WHATSAPP_* settings are present but WHATSAPP_ACCESS_TOKEN is not")}
		}
		return nil
	}

	var errs []error
	if w.PhoneNumberID == "" {
		errs = append(errs, errors.New("WHATSAPP_PHONE_NUMBER_ID is required when WHATSAPP_ACCESS_TOKEN is set"))
	}
	if w.AppSecret == "" {
		errs = append(errs, errors.New("META_APP_SECRET is required when WHATSAPP_ACCESS_TOKEN is set"))
	}
	if w.VerifyToken == "" {
		errs = append(errs, errors.New("META_VERIFY_TOKEN is required when WHATSAPP_ACCESS_TOKEN is set"))
	}
	return errs
}

// DirectMessaging configures Messenger (Page token and Page ID) or Instagram
// Login (Instagram User token and professional account ID). META_* settings
// are shared with WhatsApp because these products belong to the same app.
type DirectMessaging struct {
	AccessToken  string
	AccountID    string
	AppSecret    string
	VerifyToken  string
	GraphVersion string
}

func (d DirectMessaging) Enabled() bool { return d.AccessToken != "" }

func loadDirectMessaging(prefix, idName string) (DirectMessaging, []error) {
	d := DirectMessaging{
		AccessToken: getenv(prefix+"_ACCESS_TOKEN", ""), AccountID: getenv(idName, ""),
		AppSecret: getenv(prefix+"_APP_SECRET", getenv("META_APP_SECRET", "")), VerifyToken: getenv("META_VERIFY_TOKEN", ""),
		GraphVersion: getenv("META_GRAPH_VERSION", ""),
	}
	var errs []error
	if !d.Enabled() {
		if d.AccountID != "" {
			errs = append(errs, fmt.Errorf("%s requires %s_ACCESS_TOKEN", idName, prefix))
		}
		return d, errs
	}
	// A slice, not a map: the startup error lists these in a fixed order so
	// two runs of the same misconfiguration produce the same log line.
	for _, setting := range []struct{ name, value string }{
		{idName, d.AccountID},
		{"META_APP_SECRET", d.AppSecret},
		{"META_VERIFY_TOKEN", d.VerifyToken},
	} {
		if setting.value == "" {
			errs = append(errs, fmt.Errorf("%s is required when %s_ACCESS_TOKEN is set", setting.name, prefix))
		}
	}
	return d, errs
}

// Enabled reports whether the Telegram channel is configured.
func (t Telegram) Enabled() bool { return t.BotToken != "" }

// Load reads configuration from the process environment.
//
// It reports every problem it finds rather than stopping at the first, so a
// misconfigured deployment surfaces all of its errors in a single startup
// failure instead of one per restart.
func Load() (Config, error) {
	var (
		cfg  Config
		errs []error
	)

	env := Environment(getenv("APP_ENV", ""))
	switch env {
	case EnvDevelopment, EnvStaging, EnvProduction:
		cfg.Env = env
	case "":
		errs = append(errs, errors.New("APP_ENV is required"))
	default:
		errs = append(errs, fmt.Errorf("APP_ENV must be one of development, staging, production: got %q", env))
	}

	port, err := strconv.Atoi(getenv("PORT", "8080"))
	switch {
	case err != nil:
		errs = append(errs, fmt.Errorf("PORT must be an integer: %w", err))
	case port < 1 || port > 65535:
		errs = append(errs, fmt.Errorf("PORT must be between 1 and 65535: got %d", port))
	default:
		cfg.Port = port
	}

	level, err := parseLevel(getenv("LOG_LEVEL", "info"))
	if err != nil {
		errs = append(errs, err)
	} else {
		cfg.LogLevel = level
	}

	// Cloud Run sends SIGKILL ten seconds after SIGTERM. Leave two seconds for
	// closing adapters and exiting after request cleanup completes.
	timeout, err := time.ParseDuration(getenv("SHUTDOWN_TIMEOUT", "8s"))
	switch {
	case err != nil:
		errs = append(errs, fmt.Errorf("SHUTDOWN_TIMEOUT must be a duration such as 8s: %w", err))
	case timeout <= 0:
		errs = append(errs, fmt.Errorf("SHUTDOWN_TIMEOUT must be positive: got %s", timeout))
	default:
		cfg.ShutdownTimeout = timeout
	}

	cfg.PublicBaseURL = strings.TrimSuffix(getenv("PUBLIC_BASE_URL", ""), "/")
	if err := validatePublicBaseURL(cfg.PublicBaseURL); err != nil {
		errs = append(errs, err)
	}

	cfg.Telegram = Telegram{
		BotToken:      getenv("TELEGRAM_BOT_TOKEN", ""),
		WebhookSecret: getenv("TELEGRAM_WEBHOOK_SECRET", ""),
		APIBaseURL:    strings.TrimSuffix(getenv("TELEGRAM_API_BASE_URL", ""), "/"),
		StaffChatID:   getenv("TELEGRAM_STAFF_CHAT_ID", ""),
	}
	errs = append(errs, cfg.Telegram.validate()...)

	cfg.WhatsApp = WhatsApp{
		ReminderTemplates: map[string]string{"en": getenv("WHATSAPP_REMINDER_TEMPLATE_EN", ""), "ru": getenv("WHATSAPP_REMINDER_TEMPLATE_RU", ""), "hy": getenv("WHATSAPP_REMINDER_TEMPLATE_HY", "")},
		AccessToken:       getenv("WHATSAPP_ACCESS_TOKEN", ""),
		PhoneNumberID:     getenv("WHATSAPP_PHONE_NUMBER_ID", ""),
		AppSecret:         getenv("META_APP_SECRET", ""),
		VerifyToken:       getenv("META_VERIFY_TOKEN", ""),
		GraphVersion:      getenv("META_GRAPH_VERSION", ""),
	}
	errs = append(errs, cfg.WhatsApp.validate()...)
	var directErrs []error
	cfg.Messenger, directErrs = loadDirectMessaging("MESSENGER", "MESSENGER_PAGE_ID")
	errs = append(errs, directErrs...)
	cfg.Instagram, directErrs = loadDirectMessaging("INSTAGRAM", "INSTAGRAM_ACCOUNT_ID")
	errs = append(errs, directErrs...)
	if !cfg.WhatsApp.Enabled() && !cfg.Messenger.Enabled() && !cfg.Instagram.Enabled() &&
		(cfg.WhatsApp.AppSecret != "" || cfg.WhatsApp.VerifyToken != "") {
		errs = append(errs, errors.New("META_* secrets are set but no Meta channel access token is configured"))
	}

	altegio, altegioErrs := loadAltegio()
	cfg.Altegio = altegio
	errs = append(errs, altegioErrs...)

	cfg.BusinessName = getenv("BUSINESS_NAME", "")
	cfg.BusinessDescription = getenv("BUSINESS_DESCRIPTION", "")
	cfg.BusinessProfile = BusinessProfile{
		WebsiteURL:  getenv("BUSINESS_WEBSITE_URL", ""),
		BookingURL:  getenv("BUSINESS_BOOKING_URL", ""),
		FacebookURL: getenv("BUSINESS_FACEBOOK_URL", ""),
		TelegramURL: getenv("BUSINESS_TELEGRAM_URL", ""),
		WhatsAppURL: getenv("BUSINESS_WHATSAPP_URL", ""),
		TikTokURL:   getenv("BUSINESS_TIKTOK_URL", ""),
		YouTubeURL:  getenv("BUSINESS_YOUTUBE_URL", ""),
		Address: LocalizedText{
			English:  getenv("BUSINESS_ADDRESS_EN", ""),
			Armenian: getenv("BUSINESS_ADDRESS_HY", ""),
			Russian:  getenv("BUSINESS_ADDRESS_RU", ""),
		},
		Phone: getenv("BUSINESS_PHONE", ""),
		Preparation: LocalizedText{
			English:  getenv("BUSINESS_PREPARATION_EN", ""),
			Armenian: getenv("BUSINESS_PREPARATION_HY", ""),
			Russian:  getenv("BUSINESS_PREPARATION_RU", ""),
		},
		Amenities: LocalizedText{
			English:  getenv("BUSINESS_AMENITIES_EN", ""),
			Armenian: getenv("BUSINESS_AMENITIES_HY", ""),
			Russian:  getenv("BUSINESS_AMENITIES_RU", ""),
		},
		InstagramURL: getenv("BUSINESS_INSTAGRAM_URL", ""),
		MapURL:       getenv("BUSINESS_MAP_URL", ""),
		YandexMapURL: getenv("BUSINESS_YANDEX_MAP_URL", ""),
		ParkingURL:   getenv("BUSINESS_PARKING_URL", ""),
	}
	for _, setting := range []struct{ name, value string }{
		{"BUSINESS_WEBSITE_URL", cfg.BusinessProfile.WebsiteURL},
		{"BUSINESS_BOOKING_URL", cfg.BusinessProfile.BookingURL},
		{"BUSINESS_FACEBOOK_URL", cfg.BusinessProfile.FacebookURL},
		{"BUSINESS_TELEGRAM_URL", cfg.BusinessProfile.TelegramURL},
		{"BUSINESS_WHATSAPP_URL", cfg.BusinessProfile.WhatsAppURL},
		{"BUSINESS_TIKTOK_URL", cfg.BusinessProfile.TikTokURL},
		{"BUSINESS_YOUTUBE_URL", cfg.BusinessProfile.YouTubeURL},
		{"BUSINESS_INSTAGRAM_URL", cfg.BusinessProfile.InstagramURL},
		{"BUSINESS_MAP_URL", cfg.BusinessProfile.MapURL},
		{"BUSINESS_YANDEX_MAP_URL", cfg.BusinessProfile.YandexMapURL},
		{"BUSINESS_PARKING_URL", cfg.BusinessProfile.ParkingURL},
	} {
		if setting.value != "" {
			if err := validateHTTPSURL(setting.name, setting.value); err != nil {
				errs = append(errs, err)
			}
		}
	}
	cfg.AI = AI{
		APIKey:             getenv("OPENAI_API_KEY", ""),
		Model:              getenv("OPENAI_MODEL", ""),
		TranscriptionModel: getenv("OPENAI_TRANSCRIPTION_MODEL", ""),
		BaseURL:            strings.TrimSuffix(getenv("OPENAI_BASE_URL", ""), "/"),
		ReasoningEffort:    getenv("OPENAI_REASONING_EFFORT", "high"),
	}
	switch cfg.AI.ReasoningEffort {
	case "none", "low", "medium", "high", "xhigh", "max":
	default:
		errs = append(errs, errors.New("OPENAI_REASONING_EFFORT is invalid"))
	}
	cfg.AI.MaxOutputTokens, err = strconv.Atoi(getenv("OPENAI_MAX_OUTPUT_TOKENS", "8192"))
	if err != nil || cfg.AI.MaxOutputTokens < 512 || cfg.AI.MaxOutputTokens > 32768 {
		errs = append(errs, errors.New("OPENAI_MAX_OUTPUT_TOKENS must be between 512 and 32768"))
	}
	if !cfg.AI.Enabled() && cfg.AI.Model != "" {
		errs = append(errs, errors.New("OPENAI_MODEL is set but OPENAI_API_KEY is not"))
	}

	storage, storageErrs := loadStorage(cfg.Env)
	cfg.Storage = storage
	errs = append(errs, storageErrs...)

	reminders, reminderErrs := loadReminders(cfg.Env, cfg.Storage.ProjectID)
	cfg.Reminders = reminders
	errs = append(errs, reminderErrs...)
	cfg.Notifications.Enabled = getenv("NATIVE_NOTIFICATIONS_ENABLED", "false") == "true"
	cfg.Notifications.WebhookSecret = getenv("ALTEGIO_WEBHOOK_SECRET", "")
	cfg.Notifications.WhatsAppTemplates = map[string]string{}
	cfg.Notifications.NativeLanguage = getenv("NATIVE_NOTIFICATION_LANGUAGE", "en")
	if raw := getenv("POSTVISIT_REVIEWS_SINCE", ""); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			errs = append(errs, errors.New("POSTVISIT_REVIEWS_SINCE must be a fixed RFC3339 activation time"))
		}
		cfg.Notifications.ReviewRequestsSince = parsed
	}
	if raw := getenv("MANUAL_BOOKING_NOTICES_SINCE", ""); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			errs = append(errs, errors.New("MANUAL_BOOKING_NOTICES_SINCE must be RFC3339"))
		}
		cfg.Notifications.ManualPermissionSince = parsed
	}
	if cfg.Notifications.NativeLanguage != "en" && cfg.Notifications.NativeLanguage != "ru" && cfg.Notifications.NativeLanguage != "hy" {
		errs = append(errs, errors.New("NATIVE_NOTIFICATION_LANGUAGE must be en, ru or hy"))
	}
	if permissionSince := getenv("NATIVE_BOOKING_PERMISSION_SINCE", ""); permissionSince != "" {
		parsed, err := time.Parse(time.RFC3339, permissionSince)
		if err != nil {
			errs = append(errs, errors.New("NATIVE_BOOKING_PERMISSION_SINCE must be the fixed time booking update requests became visible in the form"))
		}
		cfg.Notifications.BookingPermissionSince = parsed
	}
	if getenv("NATIVE_TELEGRAM_ACCOUNT_READY", "false") == "true" {
		if err := json.Unmarshal([]byte(getenv("TELEGRAM_ACCOUNT_CREDENTIALS_JSON", "")), &cfg.Notifications.TelegramAccount); err != nil {
			errs = append(errs, errors.New("studio Telegram account credentials unavailable"))
		}
		cfg.Notifications.TelegramAccount.Enabled = true
		account := cfg.Notifications.TelegramAccount
		if !cfg.Notifications.Enabled || account.AppID <= 0 || len(account.AppHash) != 32 || account.Phone == "" || account.Username == "" || len(account.EncryptionKey) != 32 {
			errs = append(errs, errors.New("studio account notifications require enabled native notifications and complete private account credentials"))
		}
	}
	if getenv("NATIVE_WHATSAPP_READY", "false") == "true" {
		if err := json.Unmarshal([]byte(getenv("WHATSAPP_BOOKING_TEMPLATES_JSON", "{}")), &cfg.Notifications.WhatsAppTemplates); err != nil {
			errs = append(errs, errors.New("WHATSAPP_BOOKING_TEMPLATES_JSON must map purpose:language to approved template names"))
		}
		for key, name := range cfg.Notifications.WhatsAppTemplates {
			purpose, lang, ok := strings.Cut(key, ":")
			if !ok || (purpose != "booking_created" && purpose != "booking_changed" && purpose != "booking_cancelled" && purpose != "review_request") || (lang != "en" && lang != "ru" && lang != "hy") || strings.TrimSpace(name) == "" {
				errs = append(errs, errors.New("invalid approved booking template configuration"))
			}
		}
	}
	if getenv("NATIVE_SMS_READY", "false") == "true" {
		if err := json.Unmarshal([]byte(getenv("SMSGATE_CREDENTIALS_JSON", "")), &cfg.Notifications.SMS); err != nil {
			errs = append(errs, errors.New("SMSGate credentials unavailable"))
		}
		cfg.Notifications.SMS.Enabled = true
		sms := cfg.Notifications.SMS
		if !cfg.Notifications.Enabled || strings.TrimSpace(sms.Username) == "" || strings.Contains(sms.Username, ":") || sms.Password == "" || strings.TrimSpace(sms.DeviceID) == "" || sms.SIMNumber < 1 || sms.SIMNumber > 3 {
			errs = append(errs, errors.New("SMS notifications require enabled native notifications, private credentials, an explicit device and SIM"))
		}
		since, err := time.Parse(time.RFC3339, getenv("NATIVE_SMS_PERMISSION_SINCE", ""))
		if err != nil || cfg.Notifications.BookingPermissionSince.IsZero() || since.Before(cfg.Notifications.BookingPermissionSince) {
			errs = append(errs, errors.New("NATIVE_SMS_PERMISSION_SINCE must be a fixed time at or after booking notification requests became visible"))
		}
		cfg.Notifications.SMSPermissionSince = since
	}
	if cfg.Notifications.Enabled {
		activated, err := time.Parse(time.RFC3339, getenv("NATIVE_NOTIFICATIONS_ACTIVATED_AT", ""))
		cfg.Notifications.ActivatedAt = activated
		if err != nil {
			errs = append(errs, errors.New("NATIVE_NOTIFICATIONS_ACTIVATED_AT must be a fixed RFC3339 activation time"))
		}
		if len(cfg.Notifications.WebhookSecret) < 32 {
			errs = append(errs, errors.New("ALTEGIO_WEBHOOK_SECRET must have at least 32 characters"))
		}
		if cfg.Storage.Backend != StorageFirestore || cfg.Reminders.Backend != RemindersCloudTasks || cfg.PublicBaseURL == "" || !cfg.Telegram.Enabled() || cfg.Altegio.UserToken == "" {
			errs = append(errs, errors.New("native notifications require Firestore, Cloud Tasks, a public URL, Telegram and Altegio private credentials"))
		}
	}

	if len(errs) > 0 {
		return Config{}, fmt.Errorf("load config: %w", errors.Join(errs...))
	}
	return cfg, nil
}

func loadReminders(env Environment, projectID string) (Reminders, []error) {
	defaultBackend := RemindersMemory
	if env == EnvProduction {
		// The deployment script enables Cloud Tasks after it learns the new
		// service URL. Disabled keeps a credentials-free first revision viable.
		defaultBackend = RemindersDisabled
	}

	cfg := Reminders{
		Backend:             ReminderBackend(getenv("REMINDER_BACKEND", string(defaultBackend))),
		ProjectID:           projectID,
		Location:            getenv("CLOUD_TASKS_LOCATION", ""),
		Queue:               getenv("CLOUD_TASKS_QUEUE", ""),
		TargetURL:           getenv("CLOUD_TASKS_TARGET_URL", ""),
		Audience:            getenv("CLOUD_TASKS_AUDIENCE", ""),
		ServiceAccountEmail: getenv("CLOUD_TASKS_SERVICE_ACCOUNT", ""),
	}

	var errs []error
	lead, err := time.ParseDuration(getenv("REMINDER_LEAD_TIME", "24h"))
	switch {
	case err != nil:
		errs = append(errs, fmt.Errorf("REMINDER_LEAD_TIME must be a duration such as 24h: %w", err))
	case lead <= 0:
		errs = append(errs, errors.New("REMINDER_LEAD_TIME must be positive"))
	default:
		cfg.LeadTime = lead
	}

	switch cfg.Backend {
	case RemindersDisabled:
		// No scheduler is wired.
	case RemindersMemory:
		if env == EnvProduction {
			errs = append(errs, errors.New(
				"REMINDER_BACKEND=memory is refused in production: timers would be lost on restart"))
		}
	case RemindersCloudTasks:
		for _, setting := range []struct{ name, value string }{
			{"GCP_PROJECT_ID", cfg.ProjectID},
			{"CLOUD_TASKS_LOCATION", cfg.Location},
			{"CLOUD_TASKS_QUEUE", cfg.Queue},
			{"CLOUD_TASKS_TARGET_URL", cfg.TargetURL},
			{"CLOUD_TASKS_AUDIENCE", cfg.Audience},
			{"CLOUD_TASKS_SERVICE_ACCOUNT", cfg.ServiceAccountEmail},
		} {
			if setting.value == "" {
				errs = append(errs, fmt.Errorf("%s is required when REMINDER_BACKEND=cloudtasks", setting.name))
			}
		}
		if cfg.TargetURL != "" {
			if err := validateHTTPSURL("CLOUD_TASKS_TARGET_URL", cfg.TargetURL); err != nil {
				errs = append(errs, err)
			}
		}
		if cfg.Audience != "" {
			if err := validateHTTPSURL("CLOUD_TASKS_AUDIENCE", cfg.Audience); err != nil {
				errs = append(errs, err)
			}
		}
	default:
		errs = append(errs, fmt.Errorf(
			"REMINDER_BACKEND must be disabled, memory or cloudtasks: got %q", cfg.Backend))
	}
	return cfg, errs
}

func validateHTTPSURL(name, raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s is not a valid URL: %w", name, err)
	}
	if parsed.Scheme != "https" || parsed.Host == "" {
		return fmt.Errorf("%s must be an absolute https URL: got %q", name, raw)
	}
	return nil
}

// validate reports every problem with the Telegram settings.
//
// An enabled channel without a webhook secret is refused rather than defaulted:
// the alternative is an unauthenticated public endpoint that anyone can post
// customer messages to.
func (t Telegram) validate() []error {
	if !t.Enabled() {
		// A configured secret with no token is a half-finished deployment, and
		// silently ignoring it would hide the mistake.
		if t.WebhookSecret != "" {
			return []error{errors.New("TELEGRAM_WEBHOOK_SECRET is set but TELEGRAM_BOT_TOKEN is not")}
		}
		return nil
	}

	var errs []error
	switch {
	case t.WebhookSecret == "":
		errs = append(errs, errors.New("TELEGRAM_WEBHOOK_SECRET is required when TELEGRAM_BOT_TOKEN is set"))
	case len(t.WebhookSecret) > 256:
		errs = append(errs, fmt.Errorf("TELEGRAM_WEBHOOK_SECRET must be at most 256 characters: got %d", len(t.WebhookSecret)))
	case !isTelegramSecret(t.WebhookSecret):
		// Telegram rejects setWebhook outright for a secret outside this set,
		// so catching it here turns a confusing API error into a clear one.
		errs = append(errs, errors.New("TELEGRAM_WEBHOOK_SECRET may only contain A-Z, a-z, 0-9, underscore and hyphen"))
	}
	return errs
}

func isTelegramSecret(s string) bool {
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z',
			r >= 'a' && r <= 'z',
			r >= '0' && r <= '9',
			r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// loadStorage decides where state is kept.
//
// Production defaults to Firestore and refuses to fall back to memory: an
// in-process store there would lose every conversation on each deploy and
// deduplicate nothing across instances, which is exactly the failure that
// produces duplicate appointments.
func loadStorage(env Environment) (Storage, []error) {
	defaultBackend := StorageMemory
	if env == EnvProduction {
		defaultBackend = StorageFirestore
	}

	cfg := Storage{
		Backend: StorageBackend(getenv("STORAGE_BACKEND", string(defaultBackend))),
		// GOOGLE_CLOUD_PROJECT is a conventional fallback used by several
		// Google-hosted environments and local tools.
		ProjectID: getenv("GCP_PROJECT_ID", getenv("GOOGLE_CLOUD_PROJECT", "")),
	}

	var errs []error
	switch cfg.Backend {
	case StorageMemory:
		if env == EnvProduction {
			errs = append(errs, errors.New(
				"STORAGE_BACKEND=memory is refused in production: state would be lost on "+
					"every deploy and not shared between instances"))
		}
	case StorageFirestore:
		if cfg.ProjectID == "" {
			errs = append(errs, errors.New("GCP_PROJECT_ID is required when STORAGE_BACKEND=firestore"))
		}
	default:
		errs = append(errs, fmt.Errorf("STORAGE_BACKEND must be memory or firestore: got %q", cfg.Backend))
	}

	return cfg, errs
}

// loadAltegio reads the scheduling system settings and reports every problem.
func loadAltegio() (Altegio, []error) {
	cfg := Altegio{
		PartnerToken: getenv("ALTEGIO_PARTNER_TOKEN", ""),
		UserToken:    getenv("ALTEGIO_USER_TOKEN", ""),
		CompanyID:    getenv("ALTEGIO_COMPANY_ID", ""),
		Currency:     getenv("ALTEGIO_CURRENCY", ""),
		BaseURL:      strings.TrimSuffix(getenv("ALTEGIO_BASE_URL", ""), "/"),
		Location:     time.UTC,
	}

	var errs []error

	// The timezone is validated even when the channel is off, because a name
	// that does not load is a deployment mistake worth reporting either way.
	if name := getenv("ALTEGIO_TIMEZONE", ""); name != "" {
		loc, err := time.LoadLocation(name)
		if err != nil {
			errs = append(errs, fmt.Errorf("ALTEGIO_TIMEZONE is not a known timezone: %w", err))
		} else {
			cfg.Location = loc
		}
	}

	if !cfg.Enabled() {
		if cfg.CompanyID != "" || cfg.UserToken != "" {
			errs = append(errs, errors.New("ALTEGIO_COMPANY_ID or ALTEGIO_USER_TOKEN is set but ALTEGIO_PARTNER_TOKEN is not"))
		}
		return cfg, errs
	}

	if cfg.CompanyID == "" {
		errs = append(errs, errors.New("ALTEGIO_COMPANY_ID is required when ALTEGIO_PARTNER_TOKEN is set"))
	}

	// Reading the catalogue works with the partner token alone, so a missing
	// user token is a warning rather than a failure. It is reported at startup
	// instead, where it can name what will not work.
	return cfg, errs
}

// validatePublicBaseURL requires an absolute HTTPS origin. Every provider this
// system targets refuses to deliver webhooks over plain HTTP.
func validatePublicBaseURL(raw string) error {
	if raw == "" {
		return nil
	}

	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("PUBLIC_BASE_URL is not a valid URL: %w", err)
	}
	if parsed.Scheme != "https" {
		return fmt.Errorf("PUBLIC_BASE_URL must use https: got %q", raw)
	}
	if parsed.Host == "" {
		return fmt.Errorf("PUBLIC_BASE_URL has no host: got %q", raw)
	}
	return nil
}

// Addr returns the listen address for the HTTP server. The host is left empty
// so the server binds every interface, which is what a container needs.
func (c Config) Addr() string {
	return fmt.Sprintf(":%d", c.Port)
}

// getenv returns the value of key, or fallback when the variable is unset or
// empty. Treating empty as unset avoids a class of deployment bug where a
// templated manifest sets a variable to the empty string.
func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func parseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("LOG_LEVEL must be one of debug, info, warn, error: got %q", s)
	}
}
