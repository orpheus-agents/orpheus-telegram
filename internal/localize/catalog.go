// Package localize renders the connector's own Telegram messages.
package localize

import (
	"embed"
	"errors"
	"os"

	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
)

//go:embed *.json
var catalogs embed.FS

type Catalog struct{ localizer *i18n.Localizer }

// Load selects one language for the entire process, including public commands.
func Load() (*Catalog, error) {
	lang, ok := os.LookupEnv("TELEGRAM_LANGUAGE")
	if !ok {
		lang = "en"
	}
	if lang != "en" && lang != "ru" {
		return nil, errors.New("TELEGRAM_LANGUAGE must be en or ru")
	}
	b := i18n.NewBundle(language.Make(lang))
	if _, err := b.LoadMessageFileFS(catalogs, lang+".json"); err != nil {
		return nil, err
	}
	return &Catalog{i18n.NewLocalizer(b, lang)}, nil
}

type Key string

const (
	VoiceFailed     Key = "voice_failed"
	VoiceLimit      Key = "voice_limit"
	Transcript      Key = "transcript"
	ID              Key = "show_ids"
	Help            Key = "help"
	Voice           Key = "voice"
	NewDialog       Key = "new_dialog"
	Stopping        Key = "stopping"
	NoRun           Key = "no_run"
	NoSession       Key = "no_session"
	Status          Key = "status"
	Conflict        Key = "conflict"
	ProfileRemoved  Key = "profile_removed"
	RequestRejected Key = "request_rejected"
	TooLarge        Key = "too_large"
	RunTimeout      Key = "run_timeout"
	RunStopped      Key = "run_stopped"
	RunCancelled    Key = "run_cancelled"
	RunFailed       Key = "run_failed"
	SessionLost     Key = "session_lost"
	BudgetExceeded  Key = "budget_exceeded"
	Undelivered     Key = "undelivered"
)

// Data contains public display values only. A zero sender or topic is absent.
type Data struct {
	UserID, ChatID, TopicID int64
	Duration                string
	Part                    int
	Profile                 string
	Active                  bool
	Tokens, Limit           int64
}

func (c *Catalog) Text(key Key, data Data) (string, error) {
	return c.localizer.Localize(&i18n.LocalizeConfig{MessageID: string(key), TemplateData: data})
}
