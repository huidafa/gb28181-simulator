package h264

import (
	"errors"

	"gb28181-camera-simulator/pkg/keyframe2img/internal/h264/bitstream"
)

// readLevelPrefix counts the leading zeros and consumes the trailing one
// (level_prefix).
func readLevelPrefix(r *bitstream.Reader) int {
	n := 0
	for r.Bit() == 0 {
		if r.Err() != nil {
			return n
		}
		n++
	}
	return n
}

// readLevels reads the levels of TotalCoeff coefficients (order 鈥?from highest
// frequency to lowest), per the ISO/IEC 14496-10 specification.
func readLevels(r *bitstream.Reader, trailingOnes, totalCoeff int) ([]int32, error) {
	level := make([]int32, totalCoeff)

	// Signs of trailing ones: bit 1 鈫?-1, 0 鈫?+1 (most significant first).
	for i := 0; i < trailingOnes; i++ {
		if r.Flag() {
			level[i] = -1
		} else {
			level[i] = 1
		}
	}

	i := trailingOnes
	suffixLength := 1

	if totalCoeff > trailingOnes {
		levelPrefix := readLevelPrefix(r)
		if levelPrefix > 15 {
			return nil, errors.New("h264: CAVLC level_prefix exceeds 15")
		}
		var levelCode int
		if totalCoeff < 11 || trailingOnes == 3 { // equivalent to suffixLength==0
			switch {
			case levelPrefix < 14:
				levelCode = levelPrefix
			case levelPrefix == 14:
				levelCode = 14 + int(r.U(4))
			default: // 15
				levelCode = 30 + int(r.U(12))
			}
		} else {
			size := suffixLength
			if levelPrefix >= 15 {
				size = 12
			}
			levelCode = (levelPrefix << 1) + int(r.U(size))
		}
		if trailingOnes < 3 {
			levelCode += 2
		}
		level[i] = int32((levelCode + 2) >> 1)
		if level[i] > 3 {
			suffixLength = 2
		}
		if levelCode&1 != 0 {
			level[i] = -level[i]
		}
		i++
	}

	for ; i < totalCoeff; i++ {
		levelPrefix := readLevelPrefix(r)
		if levelPrefix > 15 {
			return nil, errors.New("h264: CAVLC level_prefix exceeds 15")
		}
		size := suffixLength
		if levelPrefix >= 15 {
			size = 12
		}
		levelCode := (levelPrefix << suffixLength) + int(r.U(size))
		level[i] = int32((levelCode >> 1) + 1)
		if level[i] > int32(3<<(suffixLength-1)) && suffixLength < 6 {
			suffixLength++
		}
		if levelCode&1 != 0 {
			level[i] = -level[i]
		}
	}
	return level, nil
}
