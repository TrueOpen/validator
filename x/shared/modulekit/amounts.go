package modulekit

import (
	"fmt"
	"reflect"

	shared "github.com/TrueOpen/node/x/shared/types"
)

var amountType = reflect.TypeOf(shared.Amount{})

// ValidateAmounts checks that every Amount inside value, at any depth, is in
// its canonical form. Rows are stored as given, so an empty Amount would
// otherwise survive genesis and fail at its first use.
func ValidateAmounts(value any) error {
	return walkAmounts("", reflect.ValueOf(value))
}

func walkAmounts(path string, value reflect.Value) error {
	switch value.Kind() {
	case reflect.Pointer, reflect.Interface:
		if value.IsNil() {
			return nil
		}
		return walkAmounts(path, value.Elem())
	case reflect.Slice:
		if value.Type().Elem().Kind() == reflect.Uint8 {
			return nil
		}
		for i := 0; i < value.Len(); i++ {
			if err := walkAmounts(fmt.Sprintf("%s[%d]", path, i), value.Index(i)); err != nil {
				return err
			}
		}
	case reflect.Struct:
		if value.Type() == amountType {
			amount := shared.Amount{AtomicUnits: value.FieldByName("AtomicUnits").String()}
			if _, err := shared.ParseAmount(amount); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			return nil
		}
		for i := 0; i < value.NumField(); i++ {
			field := value.Type().Field(i)
			if !field.IsExported() {
				continue
			}
			name := field.Name
			if path != "" {
				name = path + "." + name
			}
			if err := walkAmounts(name, value.Field(i)); err != nil {
				return err
			}
		}
	}
	return nil
}
