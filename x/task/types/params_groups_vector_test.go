package types

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"

	gogoproto "github.com/cosmos/gogoproto/proto"
	"github.com/stretchr/testify/require"
	protov2 "google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	shared "github.com/TrueOpen/node/x/shared/types"
)

type groupsVectorField struct {
	Name   string              `json:"name"`
	Type   string              `json:"type"`
	UTF8   string              `json:"utf8"`
	Value  uint64              `json:"value"`
	Bool   bool                `json:"bool"`
	Fields []groupsVectorField `json:"fields"`
}

// groupsLead is the entry that starts an optional group in the vectors. It is not a
// field of the message.
const groupsLead = "group_lead"

// groupsNotFramed are the optional groups of the contract that this program has no
// fields for yet, by their first number. The test frames them itself, so that the
// digest of a vector with them can still be compared. An entry goes when the program
// gets the fields.
var groupsNotFramed = map[uint64]bool{232: true, 246: true}

// groupsMessage sets the fields of a vector by name, except those of the groups in
// groupsNotFramed.
func groupsMessage(t *testing.T, d protoreflect.MessageDescriptor, published groupsVectorField) protoreflect.Message {
	t.Helper()
	m := dynamicpb.NewMessage(d)
	var group uint64
	for _, f := range published.Fields {
		if f.Name == groupsLead {
			group = f.Value
			continue
		}
		fd := d.Fields().ByName(protoreflect.Name(f.Name))
		if groupsNotFramed[group] {
			require.Nil(t, fd, "%s exists now: drop %d from groupsNotFramed", f.Name, group)
			continue
		}
		require.NotNil(t, fd, "%s has no field %s", d.FullName(), f.Name)
		value := func(f groupsVectorField) protoreflect.Value {
			switch fd.Kind() {
			case protoreflect.MessageKind:
				return protoreflect.ValueOfMessage(groupsMessage(t, fd.Message(), f))
			case protoreflect.EnumKind:
				return protoreflect.ValueOfEnum(protoreflect.EnumNumber(f.Value))
			case protoreflect.Uint32Kind:
				return protoreflect.ValueOfUint32(uint32(f.Value))
			case protoreflect.Uint64Kind:
				return protoreflect.ValueOfUint64(f.Value)
			case protoreflect.BoolKind:
				return protoreflect.ValueOfBool(f.Bool)
			case protoreflect.StringKind:
				return protoreflect.ValueOfString(f.UTF8)
			}
			t.Fatalf("%s has kind %s", f.Name, fd.Kind())
			return protoreflect.Value{}
		}
		if !fd.IsList() {
			m.Set(fd, value(f))
			continue
		}
		require.Equal(t, "element_count", f.Fields[0].Name)
		list := m.Mutable(fd).List()
		for _, element := range f.Fields[1:] {
			list.Append(value(element))
		}
	}
	return m
}

// groupsFramed splits the fields of verification from the first optional group on
// into groups, by their first number.
func groupsFramed(t *testing.T, verification groupsVectorField) (order []uint64, fields map[uint64][]shared.CanonicalFieldV1) {
	t.Helper()
	fields = map[uint64][]shared.CanonicalFieldV1{}
	for _, f := range verification.Fields {
		if f.Name == groupsLead {
			order = append(order, f.Value)
		} else if len(order) == 0 {
			continue
		}
		lead := order[len(order)-1]
		switch f.Type {
		case "uint32":
			fields[lead] = append(fields[lead], shared.RawCanonicalFieldV1(shared.Uint32BE(uint32(f.Value))))
		case "uint64":
			fields[lead] = append(fields[lead], shared.RawCanonicalFieldV1(shared.Uint64BE(f.Value)))
		default:
			t.Fatalf("%s has type %s", f.Name, f.Type)
		}
	}
	return order, fields
}

// The digests of wire's vectors of the optional verification groups, computed from
// the parameters by the code that hashes them.
func TestVerificationGroupsMatchTheVectors(t *testing.T) {
	const verificationSection = 4
	raw, err := os.ReadFile("testdata/params_groups_v1.json")
	require.NoError(t, err)
	var fixture struct {
		Vectors []struct {
			Name          string              `json:"name"`
			ChainID       string              `json:"chain_id"`
			ParamsVersion uint64              `json:"params_version"`
			Fields        []groupsVectorField `json:"fields"`
			DigestHex     string              `json:"digest_hex"`
		} `json:"vectors"`
	}
	require.NoError(t, json.Unmarshal(raw, &fixture))
	files, err := gogoproto.MergedRegistry()
	require.NoError(t, err)
	descriptor, err := files.FindDescriptorByName("task.v1.TaskParamsV1")
	require.NoError(t, err)

	seen := map[uint64]bool{}
	for _, vector := range fixture.Vectors {
		t.Run(vector.Name, func(t *testing.T) {
			published := vector.Fields[2]
			encoded, err := protov2.Marshal(groupsMessage(t, descriptor.(protoreflect.MessageDescriptor), published).Interface())
			require.NoError(t, err)
			var params TaskParamsV1
			require.NoError(t, gogoproto.Unmarshal(encoded, &params))

			require.Equal(t, "verification", published.Fields[1+verificationSection].Name)
			order, groups := groupsFramed(t, published.Fields[1+verificationSection])
			sections := canonicalTaskParamsSectionFields(params, false)
			program := sections[verificationSection]
			tail := 0
			for _, lead := range order {
				seen[lead] = true
				if !groupsNotFramed[lead] {
					tail += len(groups[lead])
				}
			}
			framed := append([]shared.CanonicalFieldV1{}, program[:len(program)-tail]...)
			rest := program[len(program)-tail:]
			for _, lead := range order {
				if groupsNotFramed[lead] {
					framed = append(framed, groups[lead]...)
					continue
				}
				framed, rest = append(framed, rest[:len(groups[lead])]...), rest[len(groups[lead]):]
			}
			require.Empty(t, rest)
			sections[verificationSection] = framed

			fields := []shared.CanonicalFieldV1{shared.RawCanonicalFieldV1(shared.Uint32BE(params.SchemaVersion))}
			for _, section := range sections {
				fields = append(fields, shared.NestedCanonicalFieldV1(shared.NewCanonicalFrameBuilderV1().Field(section...).Build()))
			}
			digest, err := shared.NewCanonicalHashBuilderV1(shared.MustDomain(shared.DomainTaskParamsV1)).
				Raw([]byte(vector.ChainID), shared.Uint64BE(vector.ParamsVersion)).
				Nested(shared.NewCanonicalFrameBuilderV1().Field(fields...).Build()).Sum()
			require.NoError(t, err)
			require.Equal(t, vector.DigestHex, hex.EncodeToString(digest))
		})
	}
	for _, lead := range []uint64{199, 230, 232, 238, 209, 246} {
		require.True(t, seen[lead], "no vector sets group %d", lead)
	}
}
