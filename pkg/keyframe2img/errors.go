package keyframe2img

import "errors"

// Sentinel errors returned (wrapped with context) by the decoder.
var (
	ErrInvalidStream       = errors.New("invalid Annex-B stream")
	ErrNotKeyframe         = errors.New("input is not an intra keyframe")
	ErrMissingParameterSet = errors.New("required parameter set is missing before the keyframe")
	ErrUnsupported         = errors.New("unsupported coding tool or format")
	ErrMultiplePictures    = errors.New("input contains more than one picture")
	ErrFrameTooLarge       = errors.New("picture exceeds the configured pixel limit")
)
