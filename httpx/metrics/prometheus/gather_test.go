//go:build unit || integration

package prometheus

import (
	"strconv"
	"strings"
	"testing"

	prom "github.com/prometheus/client_golang/prometheus"
)

// series scrapes reg and returns each series as name{label="value",...},
// labels in name order, with its value: a counter's or a gauge's, or the
// number of observations in a histogram.
func series(t *testing.T, reg *prom.Registry) map[string]float64 {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]float64)
	for _, family := range families {
		for _, metric := range family.GetMetric() {
			var labels []string
			for _, pair := range metric.GetLabel() {
				labels = append(labels, pair.GetName()+"="+strconv.Quote(pair.GetValue()))
			}
			key := family.GetName() + "{" + strings.Join(labels, ",") + "}"
			counter := metric.GetCounter()
			gauge := metric.GetGauge()
			histogram := metric.GetHistogram()
			switch {
			case counter != nil:
				got[key] = counter.GetValue()
			case gauge != nil:
				got[key] = gauge.GetValue()
			case histogram != nil:
				got[key] = float64(histogram.GetSampleCount())
			default:
				t.Fatalf("%s is not a counter, a gauge or a histogram", key)
			}
		}
	}
	return got
}

// histogramBuckets returns the upper bounds and the cumulative counts of the
// buckets of the histograms reg exports under name, and the sum of what
// they observed.
func histogramBuckets(t *testing.T, reg *prom.Registry, name string) ([]float64, []uint64, float64) {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var bounds []float64
	var counts []uint64
	var sum float64
	for _, family := range families {
		familyName := family.GetName()
		if familyName != name {
			continue
		}
		for _, metric := range family.GetMetric() {
			histogram := metric.GetHistogram()
			sum += histogram.GetSampleSum()
			for _, bucket := range histogram.GetBucket() {
				bounds = append(bounds, bucket.GetUpperBound())
				counts = append(counts, bucket.GetCumulativeCount())
			}
		}
	}
	return bounds, counts, sum
}

// requireSeries fails unless reg exports every series of want at its value.
func requireSeries(t *testing.T, reg *prom.Registry, want map[string]float64) {
	t.Helper()
	got := series(t, reg)
	for key, wantValue := range want {
		gotValue, ok := got[key]
		if !ok {
			t.Errorf("series %s is missing; scraped %v", key, got)
			continue
		}
		if gotValue != wantValue {
			t.Errorf("series %s = %v, want %v", key, gotValue, wantValue)
		}
	}
}
