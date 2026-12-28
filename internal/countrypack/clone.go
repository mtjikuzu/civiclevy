package countrypack

import (
	"reflect"

	"github.com/mtjikuzu/civiclevy/internal/countrypack/celguard"
)

var guardType = reflect.TypeOf(celguard.Guard{})

// clone returns a deep copy of the pack's settings. Compiled CEL guards are
// immutable and shared between copies. Slices are copied with their exact
// length so an append on one copy cannot overwrite another copy's data.
func (p *Pack) clone() *Pack {
	if p == nil {
		return nil
	}
	return cloneValue(reflect.ValueOf(p)).Interface().(*Pack)
}

func cloneValue(v reflect.Value) reflect.Value {
	if !v.IsValid() {
		return v
	}
	switch v.Kind() {
	case reflect.Pointer:
		return clonePointer(v)
	case reflect.Interface:
		return cloneInterface(v)
	case reflect.Slice:
		return cloneSlice(v)
	case reflect.Array:
		return cloneArray(v)
	case reflect.Map:
		return cloneMap(v)
	case reflect.Struct:
		return cloneStruct(v)
	default:
		return v
	}
}

func clonePointer(v reflect.Value) reflect.Value {
	if v.IsNil() || v.Type().Elem() == guardType {
		return v
	}
	out := reflect.New(v.Type().Elem())
	out.Elem().Set(cloneValue(v.Elem()))
	return out
}

func cloneInterface(v reflect.Value) reflect.Value {
	if v.IsNil() {
		return v
	}
	out := reflect.New(v.Type()).Elem()
	out.Set(cloneValue(v.Elem()))
	return out
}

func cloneSlice(v reflect.Value) reflect.Value {
	if v.IsNil() {
		return v
	}
	out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
	for i := range v.Len() {
		out.Index(i).Set(cloneValue(v.Index(i)))
	}
	return out
}

func cloneArray(v reflect.Value) reflect.Value {
	out := reflect.New(v.Type()).Elem()
	for i := range v.Len() {
		out.Index(i).Set(cloneValue(v.Index(i)))
	}
	return out
}

func cloneMap(v reflect.Value) reflect.Value {
	if v.IsNil() {
		return v
	}
	out := reflect.MakeMapWithSize(v.Type(), v.Len())
	iter := v.MapRange()
	for iter.Next() {
		out.SetMapIndex(cloneValue(iter.Key()), cloneValue(iter.Value()))
	}
	return out
}

func cloneStruct(v reflect.Value) reflect.Value {
	if v.Type() == guardType {
		return v
	}
	out := reflect.New(v.Type()).Elem()
	out.Set(v)
	for i := range v.NumField() {
		if out.Field(i).CanSet() {
			out.Field(i).Set(cloneValue(v.Field(i)))
		}
	}
	return out
}
