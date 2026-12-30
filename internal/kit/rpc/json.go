// The JSON that calls speak. A field has the name it has in proto/, and one with the value zero is written too, so a
// reader need not know which are left out. Both names of a field are read. Also how a domain's own values become
// messages.

package rpc

import (
	"encoding/json"
	"fmt"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// writing is how a message is written.
var writing = protojson.MarshalOptions{UseProtoNames: true, EmitDefaultValues: true}

// codec is the JSON of the handlers, under one of the names that a content type gives it.
type codec string

// speaksJSON makes a handler speak the JSON of this file.
func speaksJSON() connect.HandlerOption {
	return connect.WithHandlerOptions(connect.WithCodec(codec("json")), connect.WithCodec(codec("json; charset=utf-8")))
}

// Name is the name in the content type.
func (c codec) Name() string { return string(c) }

// Marshal writes a message.
func (codec) Marshal(v any) ([]byte, error) {
	m, ok := v.(proto.Message)
	if !ok {
		return nil, fmt.Errorf("%T is no message", v)
	}
	return writing.Marshal(m)
}

// Unmarshal reads a message. Fields that this version does not know are left out.
func (codec) Unmarshal(b []byte, v any) error {
	m, ok := v.(proto.Message)
	if !ok {
		return fmt.Errorf("%T is no message", v)
	}
	return protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(b, m)
}

// As is the answer of a call: a value of the domain in the fields of a message, which have the names of its JSON.
// A value with a field that the message lacks is a mistake in the contract. An error goes through as it is.
func As[M any, P interface {
	*M
	proto.Message
}](v any, err error) (*connect.Response[M], error) {
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	out := new(M)
	if err := protojson.Unmarshal(b, P(out)); err != nil {
		return nil, fmt.Errorf("the answer does not fit %T: %w", out, err)
	}
	return connect.NewResponse(out), nil
}
