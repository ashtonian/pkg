package msgpackjson_test

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ashtonian/pkg/msgpackjson"
)

type Order struct {
	ID       OrderID        `json:"id"`
	Placed   time.Time      `json:"placed"`
	Total    float64        `json:"total"`
	Receipt  []byte         `json:"receipt,omitempty"`
	Labels   map[string]any `json:"labels,omitempty"`
	Internal string         `json:"-"`
}

// OrderID is a UUID, as github.com/google/uuid and its like define one.
type OrderID [16]byte

func (id OrderID) MarshalText() ([]byte, error) {
	text := fmt.Appendf(nil, "%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
	return text, nil
}

func (id *OrderID) UnmarshalText(text []byte) error {
	digits := strings.ReplaceAll(string(text), "-", "")
	_, err := hex.Decode(id[:], []byte(digits))
	return err
}

func sampleOrder() Order {
	order := Order{
		ID:      OrderID{0x01, 0x98, 0xa3, 0xc2, 0x7a, 0x1e, 0x7c, 0x00, 0x80, 0, 0, 0, 0, 0, 0, 1},
		Placed:  time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC),
		Total:   1000,
		Receipt: []byte("signed"),
	}
	return order
}

func ExampleWithBinaryTypes() {
	order := sampleOrder()
	binary := msgpackjson.New(msgpackjson.WithBinaryTypes())
	compact, err := binary.Marshal(order)
	if err != nil {
		fmt.Println(err)
		return
	}
	text, err := msgpackjson.Marshal(order)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(len(text), "bytes as text,", len(compact), "in binary")

	// Unmarshal reads both.
	var received Order
	err = msgpackjson.Unmarshal(compact, &received)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(received.ID == order.ID, received.Placed.Equal(order.Placed), string(received.Receipt))
	// Output:
	// 96 bytes as text, 60 in binary
	// true true signed
}

func ExampleWithNumberTypes() {
	typed := msgpackjson.New(msgpackjson.WithNumberTypes())
	data, err := typed.Marshal(map[string]any{"count": int64(9007199254740993), "ratio": 2.0})
	if err != nil {
		fmt.Println(err)
		return
	}
	var values map[string]any
	err = typed.Unmarshal(data, &values)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("%T %v, %T %v\n", values["count"], values["count"], values["ratio"], values["ratio"])
	// Output: int64 9007199254740993, float64 2
}

func ExampleWithDisallowUnknownFields() {
	data, err := msgpackjson.Marshal(map[string]any{"total": 5, "discount": 1})
	if err != nil {
		fmt.Println(err)
		return
	}
	strict := msgpackjson.New(msgpackjson.WithDisallowUnknownFields())
	var order Order
	err = strict.Unmarshal(data, &order)
	unknown, ok := errors.AsType[*msgpackjson.UnknownFieldError](err)
	if ok {
		fmt.Println("no field for", unknown.Pointer)
	}
	// Output: no field for /discount
}
