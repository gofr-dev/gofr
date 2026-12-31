package http

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_setFieldValueFromData(t *testing.T) {
	t.Run("String Field", func(t *testing.T) {
		var str string

		field := reflect.ValueOf(&str).Elem()

		err := setFieldValueFromData(field, "hello")
		require.NoError(t, err)
		assert.Equal(t, "hello", str)
	})

	t.Run("Int Field", func(t *testing.T) {
		var num int

		field := reflect.ValueOf(&num).Elem()

		err := setFieldValueFromData(field, 42)
		require.NoError(t, err)
		assert.Equal(t, 42, num)
	})

	t.Run("Float Field", func(t *testing.T) {
		var f float64

		field := reflect.ValueOf(&f).Elem()

		err := setFieldValueFromData(field, 3.14)
		require.NoError(t, err)
		assert.InEpsilon(t, 3.14, f, 0.001)
	})

	t.Run("Bool Field", func(t *testing.T) {
		var b bool

		field := reflect.ValueOf(&b).Elem()

		err := setFieldValueFromData(field, true)
		require.NoError(t, err)
		assert.True(t, b)
	})

	t.Run("Unsupported Kind", func(t *testing.T) {
		var m map[string]string

		field := reflect.ValueOf(&m).Elem()
		err := setFieldValueFromData(field, map[string]string{"a": "b"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unsupported type for field")
	})
}

type formBinderTarget struct {
	Name   string
	Age    int
	Active bool
	secret string //nolint:unused // only reached via reflection, to exercise the unexported-field path
}

func TestFormData_setInterfaceValue(t *testing.T) {
	var settable any

	tests := []struct {
		desc   string
		value  reflect.Value
		data   any
		expOK  bool
		expErr error
	}{
		{desc: "settable interface", value: reflect.ValueOf(&settable).Elem(), data: "hello", expOK: true, expErr: nil},
		{desc: "non settable value", value: reflect.ValueOf(any(1)), data: "hello", expOK: false,
			expErr: errUnsupportedInterfaceType},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			ok, err := (&formData{}).setInterfaceValue(tc.value, tc.data)

			assert.Equal(t, tc.expOK, ok)
			require.ErrorIs(t, err, tc.expErr)
		})
	}

	assert.Equal(t, "hello", settable)
}

func TestFormData_setSliceOrArrayValue(t *testing.T) {
	tests := []struct {
		desc   string
		target any
		data   string
		expOK  bool
		expErr error
		expVal any
	}{
		{desc: "slice of ints", target: &[]int{}, data: "1,2,3", expOK: true, expVal: []int{1, 2, 3}},
		{desc: "array within capacity", target: &[3]int{}, data: "1,2", expOK: true, expVal: [3]int{1, 2, 0}},
		{desc: "array capacity exceeded", target: &[2]int{}, data: "1,2,3", expOK: false,
			expErr: errDataLengthExceeded, expVal: [2]int{}},
		{desc: "invalid element", target: &[]int{}, data: "1,x", expOK: false,
			expErr: errSettingValueFailure, expVal: []int{}},
		{desc: "unsupported kind", target: new(int), data: "1", expOK: false,
			expErr: errUnsupportedKind, expVal: 0},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			value := reflect.ValueOf(tc.target).Elem()

			ok, err := (&formData{}).setSliceOrArrayValue(value, tc.data)

			assert.Equal(t, tc.expOK, ok)
			require.ErrorIs(t, err, tc.expErr)
			assert.Equal(t, tc.expVal, value.Interface())
		})
	}
}

// TestFormData_setSliceOrArrayValue_ElementsAreIndependent pins that every element gets its own value.
// The old code reused one element value across the loop, so every
// *T aliased the last value and a struct element inherited fields set by the previous element.
func TestFormData_setSliceOrArrayValue_ElementsAreIndependent(t *testing.T) {
	t.Run("slice of int pointers", func(t *testing.T) {
		var ids []*int

		ok, err := (&formData{}).setSliceOrArrayValue(reflect.ValueOf(&ids).Elem(), "1,2,3")

		require.NoError(t, err)
		assert.True(t, ok)
		require.Len(t, ids, 3)
		assert.Equal(t, 1, *ids[0])
		assert.Equal(t, 2, *ids[1])
		assert.Equal(t, 3, *ids[2])
		assert.NotSame(t, ids[0], ids[1])
	})

	t.Run("slice of string pointers", func(t *testing.T) {
		var names []*string

		_, err := (&formData{}).setSliceOrArrayValue(reflect.ValueOf(&names).Elem(), "a,b,c")

		require.NoError(t, err)
		require.Len(t, names, 3)
		assert.Equal(t, "a", *names[0])
		assert.Equal(t, "b", *names[1])
		assert.Equal(t, "c", *names[2])
	})

	t.Run("array of int pointers", func(t *testing.T) {
		var ids [3]*int

		_, err := (&formData{}).setSliceOrArrayValue(reflect.ValueOf(&ids).Elem(), "1,2")

		require.NoError(t, err)
		require.NotNil(t, ids[0])
		require.NotNil(t, ids[1])
		assert.Equal(t, 1, *ids[0])
		assert.Equal(t, 2, *ids[1])
		assert.Nil(t, ids[2])
	})

	t.Run("slice of structs does not carry fields over", func(t *testing.T) {
		var items []formBinderTarget

		_, err := (&formData{}).setSliceOrArrayValue(reflect.ValueOf(&items).Elem(), `{"name":"a"},{"age":2}`)

		require.NoError(t, err)
		assert.Equal(t, []formBinderTarget{{Name: "a"}, {Age: 2}}, items)
	})
}

func TestFormData_setStructValue(t *testing.T) {
	tests := []struct {
		desc   string
		target any
		data   string
		expOK  bool
		expErr error
		expVal any
	}{
		{desc: "all fields set case-insensitively", target: &formBinderTarget{},
			data: `{"name":"gofr","AGE":10,"active":true}`, expOK: true,
			expVal: formBinderTarget{Name: "gofr", Age: 10, Active: true}},
		{desc: "unexported field reported", target: &formBinderTarget{}, data: `{"Name":"gofr","secret":"x"}`,
			expOK: true, expErr: errUnexportedField, expVal: formBinderTarget{Name: "gofr"}},
		{desc: "mismatched int and bool types reported", target: &formBinderTarget{},
			data: `{"Name":"gofr","Age":"ten","Active":"yes"}`, expOK: true, expErr: errUnsupportedFieldType,
			expVal: formBinderTarget{Name: "gofr"}},
		{desc: "mismatched string type sets no field", target: &formBinderTarget{}, data: `{"Name":1}`,
			expOK: false, expErr: errFieldsNotSet, expVal: formBinderTarget{}},
		{desc: "empty object", target: &formBinderTarget{}, data: `{}`, expOK: false, expErr: errFieldsNotSet,
			expVal: formBinderTarget{}},
		{desc: "not a struct", target: new(int), data: `{"Name":"gofr"}`, expOK: false, expErr: errNotAStruct, expVal: 0},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			value := reflect.ValueOf(tc.target).Elem()

			ok, err := (&formData{}).setStructValue(value, tc.data)

			assert.Equal(t, tc.expOK, ok)
			require.ErrorIs(t, err, tc.expErr)
			assert.Equal(t, tc.expVal, value.Interface())
		})
	}
}

func TestFormData_setStructValue_InvalidJSON(t *testing.T) {
	tests := []struct {
		desc string
		data string
	}{
		{desc: "malformed json", data: `{"Name":`},
		{desc: "json array instead of object", data: `[1,2]`},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			var target formBinderTarget

			ok, err := (&formData{}).setStructValue(reflect.ValueOf(&target).Elem(), tc.data)

			assert.False(t, ok)
			require.Error(t, err)
			assert.Equal(t, formBinderTarget{}, target)
		})
	}
}

func TestBind_FormStructFloat(t *testing.T) {
	tests := []struct {
		desc   string
		number string
		want   float64
	}{
		{desc: "whole number", number: "2", want: 2},
		{desc: "whole decimal", number: "2.0", want: 2},
		{desc: "zero", number: "0", want: 0},
		{desc: "negative whole number", number: "-2", want: -2},
		{desc: "fraction", number: "2.5", want: 2.5},
	}

	for _, contentType := range []string{contentTypeFormURLEncoded, contentTypeMultipartForm} {
		for _, tc := range tests {
			t.Run(contentType+"/"+tc.desc, func(t *testing.T) {
				data := `{"Price":` + tc.number + `,"Weight":` + tc.number + `,"Quantity":1}`
				body := url.Values{"item": {data}}.Encode()
				mediaType := contentType

				if contentType == contentTypeMultipartForm {
					var buf bytes.Buffer

					writer := multipart.NewWriter(&buf)
					require.NoError(t, writer.WriteField("item", data))
					require.NoError(t, writer.Close())

					body = buf.String()
					mediaType = writer.FormDataContentType()
				}

				r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/products", strings.NewReader(body))
				r.Header.Set("Content-Type", mediaType)

				var target struct {
					Item struct {
						Price    float64
						Weight   float32
						Quantity int
					} `form:"item"`
				}

				require.NoError(t, NewRequest(r).Bind(&target))
				assert.InDelta(t, tc.want, target.Item.Price, 0.001)
				assert.InDelta(t, tc.want, target.Item.Weight, 0.001)
				assert.Equal(t, 1, target.Item.Quantity)
			})
		}
	}
}

func Test_setFieldValueFromData_Overflow(t *testing.T) {
	var i8 int8

	require.ErrorIs(t, setFieldValueFromData(reflect.ValueOf(&i8).Elem(), 300), strconv.ErrRange)
	assert.Zero(t, i8)

	var f32 float32

	require.ErrorIs(t, setFieldValueFromData(reflect.ValueOf(&f32).Elem(), 1e40), strconv.ErrRange)
	assert.Zero(t, f32)

	require.NoError(t, setFieldValueFromData(reflect.ValueOf(&i8).Elem(), 127))
	assert.Equal(t, int8(127), i8)
}
