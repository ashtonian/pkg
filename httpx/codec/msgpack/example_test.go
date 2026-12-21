package msgpack_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/codec/msgpack"
)

type User struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// Attachment has a field each model treats differently: JSON's model writes
// Data as base64 text and leaves Secret out; the native model writes Data as
// binary and keeps Secret.
type Attachment struct {
	Name   string `json:"name" msgpack:"name"`
	Data   []byte `json:"data" msgpack:"data"`
	Secret string `json:"-" msgpack:"secret"`
}

// EncodeRequest sends a value as MessagePack, and Do decodes the reply with
// the codec this call selects.
func Example() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := httpx.ReadAtMost(r.Body, 1<<20)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var in User
		err = msgpack.Codec.Decode(data, &in)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		out, err := msgpack.Codec.Encode(User{ID: in.ID, Name: in.Name + " (saved)"})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", msgpack.Codec.ContentType())
		_, err = w.Write(out)
		if err != nil {
			return
		}
	}))
	defer server.Close()
	client := server.Client()
	endpoint := server.URL

	run := func(ctx context.Context) error {
		// import "github.com/ashtonian/pkg/httpx/codec/msgpack"
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
		if err != nil {
			return err
		}
		err = httpx.EncodeRequest(req, msgpack.Codec, User{ID: 1, Name: "Ada"})
		if err != nil {
			return err
		}
		user, resp, err := httpx.Do[User](client, req, httpx.WithResponseCodecs(msgpack.Codec))
		if resp != nil {
			defer func() { _ = resp.Body.Close() }() // Also on a decoding error.
		}
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusOK {
			err = fmt.Errorf("saving user: HTTP %d", resp.StatusCode)
			return err
		}
		fmt.Println(user.Name)
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := run(ctx)
	if err != nil {
		fmt.Println(err)
	}
	// Output: Ada (saved)
}

// Selecting NativeCodec for one call decodes native MessagePack there,
// without registering it for the whole program.
func Example_nativeCodec() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out, err := msgpack.NativeCodec.Encode(Attachment{Name: "a.bin", Data: []byte{1, 2, 3}, Secret: "s3"})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", msgpack.NativeCodec.ContentType())
		_, err = w.Write(out)
		if err != nil {
			return
		}
	}))
	defer server.Close()
	client := server.Client()
	endpoint := server.URL

	run := func(ctx context.Context) error {
		attachment, resp, err := httpx.Get[Attachment](ctx, client, endpoint,
			httpx.WithResponseCodecs(msgpack.NativeCodec))
		if resp != nil {
			defer func() { _ = resp.Body.Close() }()
		}
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusOK {
			err = fmt.Errorf("getting attachment: HTTP %d", resp.StatusCode)
			return err
		}
		fmt.Printf("%s: %d bytes, secret %q\n", attachment.Name, len(attachment.Data), attachment.Secret)
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := run(ctx)
	if err != nil {
		fmt.Println(err)
	}
	// Output: a.bin: 3 bytes, secret "s3"
}

// The two codecs put different documents on the wire for the same value.
func Example_dataModels() {
	attachment := Attachment{Name: "a.bin", Data: []byte{1, 2, 3}, Secret: "s3"}

	run := func() error {
		jsonModel, err := msgpack.Codec.Encode(attachment)
		if err != nil {
			return err
		}
		nativeModel, err := msgpack.NativeCodec.Encode(attachment)
		if err != nil {
			return err
		}
		var sentByCodec, sentByNative map[string]any
		err = msgpack.NativeCodec.Decode(jsonModel, &sentByCodec)
		if err != nil {
			return err
		}
		err = msgpack.NativeCodec.Decode(nativeModel, &sentByNative)
		if err != nil {
			return err
		}
		fmt.Println("Codec:      ", sentByCodec)
		fmt.Println("NativeCodec:", sentByNative)
		return nil
	}
	err := run()
	if err != nil {
		fmt.Println(err)
	}
	// Output:
	// Codec:       map[data:AQID name:a.bin]
	// NativeCodec: map[data:[1 2 3] name:a.bin secret:s3]
}
