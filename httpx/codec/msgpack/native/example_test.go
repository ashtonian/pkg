package native_test

import (
	"errors"
	"fmt"
	"io"

	"github.com/ashtonian/pkg/httpx/codec/msgpack/native"
)

type Event struct {
	ID   int    `msgpack:"id"`
	Kind string `msgpack:"kind"`
}

// Unmarshal decodes a message as the library does, and refuses one whose
// lengths claim more than the message holds before allocating for them.
func ExampleUnmarshal() {
	run := func(message []byte) error {
		var event Event
		err := native.Unmarshal(message, &event)
		if err != nil {
			return err
		}
		fmt.Printf("event %d: %s\n", event.ID, event.Kind)
		return nil
	}

	message, err := native.Marshal(Event{ID: 7, Kind: "created"})
	if err != nil {
		fmt.Println(err)
		return
	}
	err = run(message)
	if err != nil {
		fmt.Println(err)
	}
	// A map32 header claiming 5,000,000 entries, and nothing after it.
	hostile := []byte{0xdf, 0x00, 0x4c, 0x4b, 0x40}
	err = run(hostile)
	fmt.Println("refused:", errors.Is(err, io.ErrUnexpectedEOF))
	// Output:
	// event 7: created
	// refused: true
}
