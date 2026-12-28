package contract

import "errors"

// ApplyOptions applies options in order and stops at the first failure.
func ApplyOptions[T any, O ~func(*T) error](dst *T, opts []O, nilMessage string) error {
	if dst == nil {
		return errors.New("contract: nil options target")
	}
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
		if dst == nil {
			return errors.New("contract: nil options target")
		}
		if !ok {
			return errors.New(message)
		}
		if set == nil {
			return errors.New("contract: nil option setter")
		}
		set(dst)
		return nil
	}
}
