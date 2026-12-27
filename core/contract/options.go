package contract

import "errors"

// ApplyOptions applies options in order and stops at the first failure.
func ApplyOptions[T any, O ~func(*T) error](dst *T, opts []O, nilMessage string) error {
	for _, opt := range opts {
		if opt == nil {
			return errors.New(nilMessage)
		}
		if err := opt(dst); err != nil {
			return err
		}
	}
	return nil
}

// CheckedOption mutates the configuration only if its argument is valid.
func CheckedOption[T any](ok bool, message string, set func(*T)) func(*T) error {
	return func(dst *T) error {
		if !ok {
			return errors.New(message)
		}
		set(dst)
		return nil
	}
}
