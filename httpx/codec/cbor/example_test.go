package cbor_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/codec/cbor"
	"github.com/google/uuid"
)

type Order struct {
	ID       uuid.UUID `json:"id"`
	PlacedAt time.Time `json:"placed_at"`
	Item     string    `json:"item"`
	Internal string    `json:"-"`
}

func newOrder() Order {
	order := Order{
		ID:       uuid.MustParse("0198a3c2-7a1e-7c00-8000-000000000001"),
		PlacedAt: time.Date(2026, 12, 31, 9, 30, 0, 0, time.UTC),
		Item:     "lamp",
		Internal: "not for the wire",
	}
	return order
}

// EncodeRequest sends a value as CBOR, and Do decodes the reply with the codec
// this call selects.
func Example() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		codec, err := cbor.New()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		data, err := httpx.ReadAtMost(r.Body, 1<<20)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var order Order
		err = codec.Decode(data, &order)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		order.Item += " (confirmed)"
		out, err := codec.Encode(order)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", codec.ContentType())
		_, err = w.Write(out)
		if err != nil {
			return
		}
	}))
	defer server.Close()
	client := server.Client()
	endpoint := server.URL
	order := newOrder()

	run := func(ctx context.Context) error {
		// import "github.com/ashtonian/pkg/httpx/codec/cbor"
		codec, err := cbor.New()
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
		if err != nil {
			return err
		}
		err = httpx.EncodeRequest(req, codec, order)
		if err != nil {
			return err
		}
		confirmed, _, err := httpx.Do[Order](client, req, httpx.WithResponseCodecs(codec))
		if err != nil {
			return err
		}
		fmt.Println(confirmed.ID, confirmed.PlacedAt, confirmed.Item)
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := run(ctx)
	if err != nil {
		fmt.Println(err)
	}
	// Output: 0198a3c2-7a1e-7c00-8000-000000000001 2026-12-31 09:30:00 +0000 UTC lamp (confirmed)
}

// An untyped target receives what encoding/json would put there.
func ExampleCodec_Decode_untyped() {
	codec, err := cbor.New()
	if err != nil {
		fmt.Println(err)
		return
	}
	data, err := codec.Encode(newOrder())
	if err != nil {
		fmt.Println(err)
		return
	}
	var document map[string]any
	err = codec.Decode(data, &document)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(document["id"], document["placed_at"], len(document))
	// Output: 0198a3c2-7a1e-7c00-8000-000000000001 2026-12-31T09:30:00Z 3
}

// Text forms keep nanoseconds, at the cost of a larger body.
func ExampleWithTextForms() {
	native, err := cbor.New()
	if err != nil {
		fmt.Println(err)
		return
	}
	text, err := cbor.New(cbor.WithTextForms())
	if err != nil {
		fmt.Println(err)
		return
	}
	at := time.Date(2026, 12, 31, 9, 30, 0, 123456789, time.UTC)
	for _, codec := range []*cbor.Codec{native, text} {
		data, err := codec.Encode(at)
		if err != nil {
			fmt.Println(err)
			return
		}
		fmt.Println(len(data), "bytes")
	}
	// Output:
	// 10 bytes
	// 33 bytes
}

// Exact numbers keep the digits of an integer that no float64 holds.
func ExampleWithExactNumbers() {
	codec, err := cbor.New(cbor.WithExactNumbers())
	if err != nil {
		fmt.Println(err)
		return
	}
	data, err := codec.Encode(map[string]int64{"id": 9007199254740993})
	if err != nil {
		fmt.Println(err)
		return
	}
	var document map[string]any
	err = codec.Decode(data, &document)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(document["id"])
	// Output: 9007199254740993
}
