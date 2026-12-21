package keyframe2img

import "fmt"

// splitAnnexB splits an Annex-B byte stream into raw NAL units (EBSP including
// the NAL header, without start codes or trailing zero bytes). Only 00 00 01
// and 00 00 00 01 start codes are accepted. Garbage before the first start
// code, empty NAL units, and non-zero trailing bytes after the last NAL are
// rejected.
func splitAnnexB(data []byte) ([][]byte, error) {
	type startCode struct{ start, payload int }

	var codes []startCode
	for i := 0; i+2 < len(data); {
		if data[i] == 0 && data[i+1] == 0 && data[i+2] == 1 {
			codes = append(codes, startCode{start: i, payload: i + 3})
			i += 3
			continue
		}
		i++
	}
	if len(codes) == 0 {
		return nil, fmt.Errorf("%w: no 00 00 01 start code found", ErrInvalidStream)
	}
	for i := 0; i < codes[0].start; i++ {
		if data[i] != 0 {
			return nil, fmt.Errorf("%w: non-zero byte before the first start code", ErrInvalidStream)
		}
	}

	nals := make([][]byte, 0, len(codes))
	for k, sc := range codes {
		end := len(data)
		if k+1 < len(codes) {
			end = codes[k+1].start
		}
		for end > sc.payload && data[end-1] == 0 {
			end--
		}
		if end == sc.payload {
			return nil, fmt.Errorf("%w: empty NAL unit #%d", ErrInvalidStream, k)
		}
		nals = append(nals, data[sc.payload:end])
	}
	return nals, nil
}

// ebspToRBSP removes emulation_prevention_three_byte bytes from an EBSP
// payload. After two zero bytes only 0x03 (followed by 0x00..0x03) may occur
// in a valid EBSP; anything else is an invalid emulation-prevention sequence.
func ebspToRBSP(ebsp []byte) ([]byte, error) {
	out := make([]byte, 0, len(ebsp))
	zeros := 0
	for i := 0; i < len(ebsp); i++ {
		b := ebsp[i]
		if zeros >= 2 {
			switch {
			case b == 0x03:
				if i+1 >= len(ebsp) || ebsp[i+1] > 0x03 {
					return nil, fmt.Errorf("%w: stray emulation_prevention_three_byte at payload offset %d", ErrInvalidStream, i)
				}
				zeros = 0
				continue
			case b <= 0x02:
				return nil, fmt.Errorf("%w: start-code emulation in NAL payload at offset %d", ErrInvalidStream, i)
			}
		}
		out = append(out, b)
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out, nil
}
