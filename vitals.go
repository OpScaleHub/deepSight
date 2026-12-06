package main

// Browser-side performance: Core Web Vitals reported by the dashboard page and
// exposed as Prometheus histograms, so server latency and what the visitor
// actually experienced can be compared. Nothing identifying is sent or kept.

import (
	"encoding/json"
	"html/template"
	"math"
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
)

const vitalsMaxBody = 2048

var (
	promWebVitalMs = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "deepsight_web_vital_ms",
		Help:    "Browser-reported timing in milliseconds by vital (LCP, FCP, TTFB, INP)",
		Buckets: []float64{50, 100, 200, 400, 800, 1200, 1800, 2500, 4000, 6000, 10000},
	}, []string{"name"})

	promWebVitalCLS = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "deepsight_web_vital_cls",
		Help:    "Browser-reported cumulative layout shift (unitless)",
		Buckets: []float64{0.01, 0.025, 0.05, 0.1, 0.15, 0.25, 0.5, 1},
	})
)

// recordVitals observes the accepted values and returns how many it kept.
// Unknown names, NaN/Inf, negative and absurdly large values are dropped.
func recordVitals(m map[string]float64) int {
	n := 0
	for name, v := range m {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			continue
		}
		switch name {
		case "LCP", "FCP", "TTFB", "INP":
			if v > 60_000 {
				continue
			}
			promWebVitalMs.WithLabelValues(name).Observe(v)
		case "CLS":
			if v > 10 {
				continue
			}
			promWebVitalCLS.Observe(v)
		default:
			continue
		}
		n++
	}
	return n
}

// vitalsHandler receives one beacon per page view: {"metrics":{"LCP":1234,...}}.
func (s *Server) vitalsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, vitalsMaxBody)
	var in struct {
		Metrics map[string]float64 `json:"metrics"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	recordVitals(in.Metrics)
	w.WriteHeader(http.StatusNoContent)
}

// vitalsSnippet collects the vitals with the standard PerformanceObserver API
// (no library) and sends them once, when the tab is hidden. INP is
// approximated as the longest interaction seen during the page view.
const vitalsSnippet = `<script>(function(){
if(!('PerformanceObserver' in window)||!navigator.sendBeacon)return;
var m={},cls=0,sent=false;
function obs(type,cb,extra){try{var o={type:type,buffered:true};if(extra)for(var k in extra)o[k]=extra[k];new PerformanceObserver(function(l){cb(l.getEntries())}).observe(o);}catch(e){}}
obs('largest-contentful-paint',function(es){var e=es[es.length-1];if(e)m.LCP=e.startTime;});
obs('layout-shift',function(es){es.forEach(function(e){if(!e.hadRecentInput)cls+=e.value;});m.CLS=cls;});
obs('paint',function(es){es.forEach(function(e){if(e.name==='first-contentful-paint')m.FCP=e.startTime;});});
obs('navigation',function(es){var e=es[0];if(e&&e.responseStart>0)m.TTFB=e.responseStart;});
obs('event',function(es){es.forEach(function(e){if(e.interactionId&&(m.INP===undefined||e.duration>m.INP))m.INP=e.duration;});},{durationThreshold:40});
document.addEventListener('visibilitychange',function(){
if(document.visibilityState!=='hidden'||sent)return;
if(m.CLS===undefined)m.CLS=0;
if(!Object.keys(m).length)return;
sent=true;
navigator.sendBeacon('/api/vitals',new Blob([JSON.stringify({metrics:m})],{type:'application/json'}));
});
})();</script>`

// headSnippet fills the template's head slot: HVO's browser snippet (when
// configured) followed by the Web Vitals collector.
func headSnippet() template.HTML {
	// #nosec G203 -- vitalsSnippet is a constant.
	return hvoRUM() + template.HTML(vitalsSnippet)
}
