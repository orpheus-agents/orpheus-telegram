package config

import (
	"cmp"
	"errors"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

type Transcription struct {
	Key, Model, BaseURL, ProxyURL string
}

type Process struct {
	Transcription   Transcription
	Listen          string
	DatabaseURL     string
	OrpheusURL      string
	OrpheusKey      string
	CatalogTimeout  time.Duration
	ProxyURL        string
	Workflows       []Workflow
	MaxRequestBytes int
}

// LoadWorkflowFiles uses the same directory for offline checks and startup.
func LoadWorkflowFiles() ([]Workflow, error) {
	return LoadWorkflows(cmp.Or(os.Getenv("WORKFLOWS_DIR"), "workflows"))
}

func LoadProcess() (Process, error) {
	p := Process{
		Transcription: Transcription{
			Key:      os.Getenv("TRANSCRIPTION_API_KEY"),
			Model:    cmp.Or(os.Getenv("TRANSCRIPTION_MODEL"), "gpt-transcribe"),
			BaseURL:  cmp.Or(os.Getenv("TRANSCRIPTION_BASE_URL"), "https://api.openai.com/v1"),
			ProxyURL: os.Getenv("TRANSCRIPTION_PROXY_URL"),
		},
		DatabaseURL: os.Getenv("DATABASE_URL"),
		OrpheusURL:  os.Getenv("ORPHEUS_BASE_URL"),
		OrpheusKey:  os.Getenv("ORPHEUS_API_KEY"),
		ProxyURL:    os.Getenv("TELEGRAM_PROXY_URL"),
	}
	if strings.TrimSpace(p.DatabaseURL) == "" || strings.TrimSpace(p.OrpheusURL) == "" || strings.TrimSpace(p.OrpheusKey) == "" {
		return Process{}, errors.New("DATABASE_URL, ORPHEUS_BASE_URL and ORPHEUS_API_KEY are required")
	}
	n, err := strconv.Atoi(cmp.Or(os.Getenv("MAX_REQUEST_BYTES"), "1048576"))
	if err != nil || n < 16384 || n > 1<<20 {
		return Process{}, errors.New("MAX_REQUEST_BYTES must be between 16384 and 1048576")
	}
	p.MaxRequestBytes = n
	p.CatalogTimeout, err = time.ParseDuration(cmp.Or(os.Getenv("ORPHEUS_CATALOG_TIMEOUT"), "30s"))
	if err != nil || p.CatalogTimeout < time.Second {
		return Process{}, errors.New("ORPHEUS_CATALOG_TIMEOUT must be a duration of at least one second")
	}
	p.Listen, err = ListenAddress()
	if err != nil {
		return Process{}, err
	}
	p.Workflows, err = LoadWorkflowFiles()
	if err != nil {
		return Process{}, err
	}
	for _, w := range p.Workflows {
		if w.Voice.Enabled() && strings.TrimSpace(p.Transcription.Key) == "" {
			return Process{}, errors.New("TRANSCRIPTION_API_KEY is required for voice workflows")
		}
		if strings.TrimSpace(os.Getenv(w.Telegram.TokenEnv)) == "" {
			return Process{}, errors.New("missing token in " + w.Telegram.TokenEnv)
		}
	}
	return p, nil
}

func ListenAddress() (string, error) {
	addr := cmp.Or(os.Getenv("LISTEN_ADDR"), ":8080")
	host, port, err := net.SplitHostPort(addr)
	n, e := strconv.Atoi(port)
	if err != nil || e != nil || n < 1 || n > 65535 || host != "" && host != "localhost" && net.ParseIP(host) == nil {
		return "", errors.New("LISTEN_ADDR must specify a local IP or localhost and TCP port")
	}
	return net.JoinHostPort(host, strconv.Itoa(n)), nil
}
