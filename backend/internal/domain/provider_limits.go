package domain

import "time"

// ProviderLimitsState says whether a harness's own sign-in has usage limits AO
// could read, and if not, why.
type ProviderLimitsState string

// Provider limit states.
const (
	ProviderLimitsOK             ProviderLimitsState = "ok"
	ProviderLimitsNotInstalled   ProviderLimitsState = "not_installed"
	ProviderLimitsSignedOut      ProviderLimitsState = "signed_out"
	ProviderLimitsAPIKey         ProviderLimitsState = "api_key"
	ProviderLimitsUpdateRequired ProviderLimitsState = "update_required"
	ProviderLimitsUnsupported    ProviderLimitsState = "unsupported"
	ProviderLimitsUnavailable    ProviderLimitsState = "unavailable"
)

// ProviderLimits is the usage limits of the one sign-in a harness has on this
// computer, for a harness AO keeps no accounts for.
type ProviderLimits struct {
	Harness AgentHarness              `json:"harness" enum:"agy"`
	State   ProviderLimitsState       `json:"state" enum:"ok,not_installed,signed_out,api_key,update_required,unsupported,unavailable"`
	Windows []AgentAccountLimitWindow `json:"windows"`
	// FetchedAt is when Windows were read. A later failed check keeps both.
	FetchedAt *time.Time `json:"fetchedAt,omitempty"`
	// Problem is the CLI's own account of a failed check, kept as detail.
	Problem string `json:"problem,omitempty"`
	// RetryAfter is how long the reader should wait before reading again on its
	// own; zero leaves it to the cache.
	RetryAfter time.Duration `json:"-"`
	// Stop means no further read may run until the daemon restarts.
	Stop bool `json:"-"`
}
