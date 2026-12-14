package clean

import "fmt"

func F(err error) error {
	return fmt.Errorf("wrap: %w", err)
}
