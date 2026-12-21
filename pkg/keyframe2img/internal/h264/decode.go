package h264

import "errors"

// Errors for decoder branches that are not implemented.
var (
	ErrNotImplemented = errors.New("h264: decoding of this MB branch is not yet implemented")
	ErrInterSlice     = errors.New("h264: inter-frame slices (P/B) are not yet implemented")
)
