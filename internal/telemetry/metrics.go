package telemetry

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics belongs to one connector process. No Telegram identifiers are labels.
type Metrics struct {
	Handler                          http.Handler
	Poll                             *prometheus.GaugeVec
	Waiting, Oldest, Active, Sampled prometheus.Gauge
	Errors, Retries, Undeliverable   prometheus.Counter
}

func New() *Metrics {
	r := prometheus.NewRegistry()
	r.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	const prefix = "orpheus_telegram_"
	gauge := func(name, help string) prometheus.Gauge {
		g := prometheus.NewGauge(prometheus.GaugeOpts{Name: prefix + name, Help: help})
		r.MustRegister(g)
		return g
	}
	counter := func(name, help string) prometheus.Counter {
		c := prometheus.NewCounter(prometheus.CounterOpts{Name: prefix + name, Help: help})
		r.MustRegister(c)
		return c
	}
	poll := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: prefix + "last_poll_timestamp_seconds", Help: "Last successful poll and page commit, including empty polls."}, []string{"slot"})
	r.MustRegister(poll)
	return &Metrics{
		Handler:       promhttp.HandlerFor(r, promhttp.HandlerOpts{MaxRequestsInFlight: 4}),
		Poll:          poll,
		Waiting:       gauge("pending_inputs", "Unprocessed trigger messages."),
		Oldest:        gauge("oldest_input_age_seconds", "Age of the oldest waiting trigger at the last sample."),
		Sampled:       gauge("queue_sample_timestamp_seconds", "Last successful queue sample."),
		Active:        gauge("active_run_slots", "Reserved run slots, including pending admissions and cancellations."),
		Errors:        counter("delivery_errors_total", "Unsuccessful attempts to send queued messages."),
		Retries:       counter("delivery_retries_total", "Repeated attempts to send queued messages."),
		Undeliverable: counter("undeliverable_total", "Delivery parts retired after permanent errors or exhausted attempts."),
	}
}
