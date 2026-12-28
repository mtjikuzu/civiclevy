// Package testpack shares the parsed embedded country pack across tests.
// Production callers load it once at startup; tests load it per test server,
// where repeating the decode, validation and CEL compilation costs a large
// share of their CPU time.
package testpack

import (
	"fmt"
	"reflect"
	"sync"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/countrypack/celguard"
)

var guardType = reflect.TypeOf(celguard.Guard{})

type packCache struct {
	sync.Mutex
	pack *countrypack.Pack
}

var shared packCache

// Default returns a fresh copy of the embedded reference pack validated
// against c. The first call loads and validates the shared template; later
// calls copy it because tests may mutate their pack independently.
func Default(c clock.Clock) (*countrypack.Pack, error) {
	return shared.defaultPack(c)
}

func (cache *packCache) defaultPack(c clock.Clock) (*countrypack.Pack, error) {
	if c == nil {
		c = clock.RealClock{}
	}
	pack, err := cache.load(c)
	if err != nil {
		return nil, err
	}
	if err := checkClock(pack, c.Now()); err != nil {
		return nil, err
	}
	return clonePack(pack), nil
}

func (cache *packCache) load(c clock.Clock) (*countrypack.Pack, error) {
	cache.Lock()
	defer cache.Unlock()
	if cache.pack != nil {
		return cache.pack, nil
	}
	pack, err := countrypack.Default(c)
	if err != nil {
		return nil, err
	}
	cache.pack = pack
	return pack, nil
}

func checkClock(pack *countrypack.Pack, now time.Time) error {
	from, err := time.Parse(time.DateOnly, pack.ValidFrom)
	if err != nil {
		return fmt.Errorf("pack validFrom: invalid date")
	}
	until, err := time.Parse(time.DateOnly, pack.ValidUntil)
	if err != nil {
		return fmt.Errorf("pack validUntil: invalid date")
	}
	if !until.After(from) {
		return fmt.Errorf("pack validUntil: must be after validFrom")
	}
	if now.Before(from) || !now.Before(until.AddDate(0, 0, 1)) {
		return fmt.Errorf("pack edition: inactive edition")
	}
	day := countrypack.StatutoryDay(pack, now)
	for action, family := range pack.Notices {
		active := false
		for _, template := range family.Templates {
			if day >= template.EffectiveFrom && (template.EffectiveUntil == "" || day < template.EffectiveUntil) {
				active = true
				break
			}
		}
		if !active {
			return fmt.Errorf("pack notices.%s: no template in force", action)
		}
	}
	return nil
}

func clonePack(p *countrypack.Pack) *countrypack.Pack {
	if p == nil {
		return nil
	}
	return cloneValue(reflect.ValueOf(p)).Interface().(*countrypack.Pack)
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
