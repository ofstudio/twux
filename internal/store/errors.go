package store

import "errors"

// ErrNotFound is returned when the requested record is not found.
var ErrNotFound = errors.New("not found")
