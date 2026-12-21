// Package nal defines the H.264 NAL unit types used by the decoder.
package nal

// Type is the NAL unit type (nal_unit_type, ISO/IEC 14496-10).
type Type uint8

// TypeIDR identifies a coded slice of an IDR picture (key frame).
const TypeIDR Type = 5
