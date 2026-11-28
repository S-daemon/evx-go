// Envelope types and the route table.
//
// The descriptors (desc0.bin, desc1.bin) and routes.json are generated
// data vendored from the reference client muse-cli (MIT, Nik Ships),
// which extracted them from the muse.ai web bundle. They are generated
// data: do not hand-edit them. The descriptors ship as base64 text
// because the GitHub push path only accepts UTF-8 files; the loader
// decodes them back to the same bytes. If the protocol drifts,
// re-derive them from a fresh web bundle instead of patching constants.
//
// Messages are built dynamically (dynamicpb) from the descriptors, so
// no generated Go code is needed.
package gateway

import (
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

//go:embed desc0.bin.b64
var desc0B64 string

//go:embed desc1.bin.b64
var desc1B64 string

//go:embed routes.json
var routesJSON []byte

// Route is one entry of the 402-method route table.
type Route struct {
	Method           string `json:"method"`
	HTTP             string `json:"http"`
	Path             string `json:"path"`
	Service          string `json:"service"`
	RequestBody      string `json:"requestBody"`
	RequestTimeoutMs int64  `json:"requestTimeoutMs"`
}

// Routes maps method name -> route.
var Routes map[string]Route

// ServiceIDs maps a service name to its numeric id on the wire.
var ServiceIDs = map[string]int32{
	"daemon": 0, "sentinel": 1, "vault": 2, "authd": 3, "ssh_access": 4, "yolk": 5,
}

var fileRegistry protoregistry.Files

func init() {
	for _, b64 := range []string{desc0B64, desc1B64} {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
		if err != nil {
			panic(fmt.Sprintf("evx: bad descriptor base64: %v", err))
		}
		var fdp descriptorpb.FileDescriptorProto
		if err := proto.Unmarshal(raw, &fdp); err != nil {
			panic(fmt.Sprintf("evx: bad descriptor: %v", err))
		}
		fd, err := protodesc.NewFile(&fdp, &fileRegistry)
		if err != nil {
			panic(fmt.Sprintf("evx: bad descriptor file: %v", err))
		}
		if err := fileRegistry.RegisterFile(fd); err != nil {
			panic(fmt.Sprintf("evx: cannot register descriptor: %v", err))
		}
	}
	var entries []Route
	if err := json.Unmarshal(routesJSON, &entries); err != nil {
		panic(fmt.Sprintf("evx: bad routes.json: %v", err))
	}
	Routes = make(map[string]Route, len(entries))
	for _, e := range entries {
		Routes[e.Method] = e
	}
}

// newMessage builds an empty dynamic message for a fully-qualified name.
func newMessage(fullName string) *dynamicpb.Message {
	d, err := fileRegistry.FindDescriptorByName(protoreflect.FullName(fullName))
	if err != nil {
		panic(fmt.Sprintf("evx: unknown message %s: %v", fullName, err))
	}
	md, ok := d.(protoreflect.MessageDescriptor)
	if !ok {
		panic(fmt.Sprintf("evx: %s is not a message", fullName))
	}
	return dynamicpb.NewMessage(md)
}

// field returns a message's field descriptor by name.
func field(m *dynamicpb.Message, name string) protoreflect.FieldDescriptor {
	fd := m.Descriptor().Fields().ByName(protoreflect.Name(name))
	if fd == nil {
		panic(fmt.Sprintf("evx: no field %s on %s", name, m.Descriptor().FullName()))
	}
	return fd
}

func setInt(m *dynamicpb.Message, name string, v int64) {
	m.Set(field(m, name), protoreflect.ValueOfInt64(v))
}

func setInt32(m *dynamicpb.Message, name string, v int32) {
	m.Set(field(m, name), protoreflect.ValueOfInt32(v))
}

func setUint(m *dynamicpb.Message, name string, v uint32) {
	m.Set(field(m, name), protoreflect.ValueOfUint32(v))
}

func setString(m *dynamicpb.Message, name, v string) {
	m.Set(field(m, name), protoreflect.ValueOfString(v))
}

func setBool(m *dynamicpb.Message, name string, v bool) {
	m.Set(field(m, name), protoreflect.ValueOfBool(v))
}

func setBytes(m *dynamicpb.Message, name string, v []byte) {
	m.Set(field(m, name), protoreflect.ValueOfBytes(v))
}

func setEnum(m *dynamicpb.Message, name string, v int32) {
	m.Set(field(m, name), protoreflect.ValueOfEnum(protoreflect.EnumNumber(v)))
}

func setMessage(m *dynamicpb.Message, name string, v *dynamicpb.Message) {
	m.Set(field(m, name), protoreflect.ValueOfMessage(v))
}

func getInt(m *dynamicpb.Message, name string) int64 {
	return m.Get(field(m, name)).Int()
}

func getUint(m *dynamicpb.Message, name string) uint32 {
	return uint32(m.Get(field(m, name)).Uint())
}

func getString(m *dynamicpb.Message, name string) string {
	return m.Get(field(m, name)).String()
}

func getBool(m *dynamicpb.Message, name string) bool {
	return m.Get(field(m, name)).Bool()
}

func getBytes(m *dynamicpb.Message, name string) []byte {
	return m.Get(field(m, name)).Bytes()
}

func getMessage(m *dynamicpb.Message, name string) *dynamicpb.Message {
	v := m.Get(field(m, name))
	if !v.IsValid() {
		return nil
	}
	msg, ok := v.Message().Interface().(*dynamicpb.Message)
	if !ok {
		return nil
	}
	return msg
}

// whichOneof returns the name of the set field in a oneof, or "".
func whichOneof(m *dynamicpb.Message, oneofName string) string {
	od := m.Descriptor().Oneofs().ByName(protoreflect.Name(oneofName))
	if od == nil {
		return ""
	}
	f := m.WhichOneof(od)
	if f == nil {
		return ""
	}
	return string(f.Name())
}

// appendMessages appends messages to a repeated message field.
func appendMessages(m *dynamicpb.Message, name string, msgs ...*dynamicpb.Message) {
	fd := field(m, name)
	list := m.Mutable(fd).List()
	for _, msg := range msgs {
		list.Append(protoreflect.ValueOfMessage(msg))
	}
}

// repeatedMessages reads a repeated message field.
func repeatedMessages(m *dynamicpb.Message, name string) []*dynamicpb.Message {
	fd := field(m, name)
	list := m.Get(fd).List()
	out := make([]*dynamicpb.Message, 0, list.Len())
	for i := 0; i < list.Len(); i++ {
		if msg, ok := list.Get(i).Message().Interface().(*dynamicpb.Message); ok {
			out = append(out, msg)
		}
	}
	return out
}
