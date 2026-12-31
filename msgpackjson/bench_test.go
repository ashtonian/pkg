package msgpackjson

import (
	"encoding/binary"
	"encoding/json"
	"testing"
	"time"

	wire "github.com/vmihailenco/msgpack/v5"
)

// row is one of a page of results, which has no maps.
type row struct {
	ID        testID    `json:"id" msgpack:"id"`
	OwnerID   testID    `json:"owner_id" msgpack:"owner_id"`
	CreatedAt time.Time `json:"created_at" msgpack:"created_at"`
	UpdatedAt time.Time `json:"updated_at" msgpack:"updated_at"`
	Name      string    `json:"name" msgpack:"name"`
	Status    string    `json:"status" msgpack:"status"`
	Note      *string   `json:"note,omitempty" msgpack:"note,omitempty"`
	Count     int       `json:"count" msgpack:"count"`
	Score     float64   `json:"score" msgpack:"score"`
	Active    bool      `json:"active" msgpack:"active"`
	Tags      []string  `json:"tags" msgpack:"tags"`
}

func samplePage() []row {
	rows := make([]row, 100)
	note := "checked on arrival"
	at := time.Date(2026, 3, 4, 5, 6, 7, 891000000, time.UTC)
	for i := range rows {
		id := testID{0x01, 0x98, 0xa3, 0xc2, 0x7a, 0x1e, 0x7c, 0x00, 0x80}
		binary.BigEndian.PutUint32(id[12:], uint32(i))
		rows[i] = row{
			ID: id, OwnerID: testID{0x01, 0x98, 0xa3, 0xc2, 0x7a, 0x1e, 0x7c, 0x01, 0x80}, CreatedAt: at.Add(time.Duration(i) * time.Second), UpdatedAt: at.Add(time.Hour),
			Name: "Pump station", Status: "running", Count: i * 37, Score: float64(i) + 0.25, Active: i%3 != 0, Tags: []string{"north", "critical"},
		}
		if i%2 == 0 {
			rows[i].Note = &note
		}
	}
	return rows
}

// event is a message with several small maps.
type event struct {
	TraceID    string               `json:"trace_id" msgpack:"trace_id"`
	DeviceID   string               `json:"device_id,omitempty" msgpack:"device_id,omitempty"`
	Channel    string               `json:"channel,omitempty" msgpack:"channel,omitempty"`
	Value      any                  `json:"value,omitempty" msgpack:"value,omitempty"`
	Payload    []byte               `json:"payload,omitempty" msgpack:"payload,omitempty"`
	Timestamp  time.Time            `json:"timestamp" msgpack:"timestamp"`
	StageTimes map[string]time.Time `json:"stage_times,omitempty" msgpack:"stage_times,omitempty"`
	Labels     map[string]string    `json:"labels,omitempty" msgpack:"labels,omitempty"`
	Attributes map[string]any       `json:"attributes,omitempty" msgpack:"attributes,omitempty"`
	Metadata   map[string]string    `json:"metadata,omitempty" msgpack:"metadata,omitempty"`
}

func sampleEvent() *event {
	at := time.Date(2026, 3, 4, 5, 6, 7, 891000000, time.UTC)
	value := &event{
		TraceID: "0198a3c2-7a1e-7c00-8000-000000000001", DeviceID: "0198a3c2-7a1e-7c00-8000-000000000002", Channel: "temperature", Value: 22.5,
		Payload: []byte(`{"temperature":22.5}`), Timestamp: at,
		StageTimes: map[string]time.Time{"received": at, "parsed": at.Add(time.Millisecond), "stored": at.Add(2 * time.Millisecond)},
		Labels:     map[string]string{"site": "north", "line": "4", "zone": "b", "floor": "2"},
		Attributes: map[string]any{"firmware": "4.2.1", "model": "TX-200", "interval": 30, "calibrated": true},
		Metadata:   map[string]string{"topic": "devices/1/telemetry"},
	}
	return value
}

type benchmarkCodec struct {
	name      string
	marshal   func(any) ([]byte, error)
	unmarshal func([]byte, any) error
}

func benchmarkCodecs() []benchmarkCodec {
	binaryTypes := New(WithBinaryTypes())
	codecs := []benchmarkCodec{
		{"msgpackjson", Marshal, Unmarshal},
		{"msgpackjson-binary", binaryTypes.Marshal, binaryTypes.Unmarshal},
		{"json", json.Marshal, json.Unmarshal},
		{"through-json-text", marshalThroughText, unmarshalThroughText},
		{"msgpack-native", wire.Marshal, wire.Unmarshal},
	}
	return codecs
}

func BenchmarkMarshal(b *testing.B) {
	for _, shape := range []struct {
		name  string
		value any
	}{{"page", samplePage()}, {"event", sampleEvent()}} {
		for _, codec := range benchmarkCodecs() {
			b.Run(shape.name+"/"+codec.name, func(b *testing.B) {
				b.ReportAllocs()
				var size int
				for b.Loop() {
					data, err := codec.marshal(shape.value)
					if err != nil {
						b.Fatal(err)
					}
					size = len(data)
				}
				b.ReportMetric(float64(size), "document-B")
			})
		}
	}
}

func BenchmarkUnmarshal(b *testing.B) {
	for _, shape := range []struct {
		name      string
		value     any
		newTarget func() any
	}{
		{"page", samplePage(), func() any {
			target := new([]row)
			return target
		}},
		{"event", sampleEvent(), func() any {
			target := new(event)
			return target
		}},
	} {
		for _, codec := range benchmarkCodecs() {
			data, err := codec.marshal(shape.value)
			if err != nil {
				b.Fatal(err)
			}
			b.Run(shape.name+"/"+codec.name, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					err := codec.unmarshal(data, shape.newTarget())
					if err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
