package h264

import (
	"fmt"

	"gb28181-camera-simulator/pkg/keyframe2img/internal/h264/bitstream"
)

// zigzag4x4 鈥?frame zig-zag scan: scan position 鈫?raster index of
// the 4x4 block (row*4 + col).
var zigzag4x4 = [16]int{0, 1, 4, 8, 5, 2, 3, 6, 9, 12, 13, 10, 7, 11, 14, 15}

// residualBlockCAVLC parses a single residual block and returns the
// coefficients in scan order (index = scan position), of length maxNumCoeff,
// plus the number of nonzero ones. nC 鈥?the neighbor context (or -1 for chroma DC).
func residualBlockCAVLC(r *bitstream.Reader, nC, maxNumCoeff int) ([]int32, int, error) {
	trailingOnes, totalCoeff := decodeCoeffToken(r, nC)
	if err := r.Err(); err != nil {
		return nil, 0, err
	}
	if totalCoeff < 0 || totalCoeff > maxNumCoeff || trailingOnes < 0 ||
		trailingOnes > totalCoeff || trailingOnes > 3 {
		return nil, 0, fmt.Errorf("h264: invalid coeff_token (trailingOnes=%d, totalCoeff=%d, max=%d)", trailingOnes, totalCoeff, maxNumCoeff)
	}
	coeff := make([]int32, maxNumCoeff)
	if totalCoeff == 0 {
		return coeff, 0, nil
	}
	levels, err := readLevels(r, trailingOnes, totalCoeff)
	if err != nil {
		return nil, 0, err
	}

	zerosLeft := 0
	if totalCoeff < maxNumCoeff {
		if nC == -1 {
			zerosLeft = decodeTotalZerosChromaDC(r, totalCoeff)
		} else {
			zerosLeft = decodeTotalZeros(r, totalCoeff)
		}
		if zerosLeft < 0 || zerosLeft > maxNumCoeff-totalCoeff {
			return nil, 0, fmt.Errorf("h264: invalid total_zeros %d (totalCoeff=%d, max=%d)", zerosLeft, totalCoeff, maxNumCoeff)
		}
	}

	runs := make([]int, totalCoeff)
	for i := 0; i < totalCoeff-1; i++ {
		if zerosLeft > 0 {
			runs[i] = decodeRunBefore(r, zerosLeft)
		}
		zerosLeft -= runs[i]
	}
	if zerosLeft < 0 {
		zerosLeft = 0
	}
	runs[totalCoeff-1] = zerosLeft

	coeffNum := -1
	for i := totalCoeff - 1; i >= 0; i-- {
		coeffNum += runs[i] + 1
		if coeffNum >= maxNumCoeff {
			return nil, 0, fmt.Errorf("h264: CAVLC run_before places coefficient outside block (index %d, max %d)", coeffNum, maxNumCoeff)
		}
		if coeffNum >= 0 {
			coeff[coeffNum] = levels[i]
		}
	}
	if r.Err() != nil {
		return nil, 0, r.Err()
	}
	return coeff, totalCoeff, nil
}

// inverseScan4x4 places 16 coefficients from scan order into the raster order of
// the 4x4 block (zig-zag, frame MB).
func inverseScan4x4(scan []int32) [16]int32 {
	var block [16]int32
	for s := 0; s < 16 && s < len(scan); s++ {
		block[zigzag4x4[s]] = scan[s]
	}
	return block
}
