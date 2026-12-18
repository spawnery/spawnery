/*
Copyright paul_wtf.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package mcjoin

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
)

const (
	tagEnd = iota
	tagByte
	tagShort
	tagInt
	tagLong
	tagFloat
	tagDouble
	tagByteArray
	tagString
	tagList
	tagCompound
	tagIntArray
	tagLongArray
)

// maxNBTDepth is the vanilla NbtAccounter's bound.
const maxNBTDepth = 512

// readNBT reads one network NBT value: a type byte and a payload, with no root
// name. Compounds become map[string]any, lists []any, integers int64, floating
// point float64, strings string; arrays are read and dropped. An End tag is nil.
func readNBT(r *bytes.Reader) (any, error) {
	typ, err := r.ReadByte()
	if err != nil {
		return nil, fmt.Errorf("read an NBT type: %w", err)
	}
	return readNBTPayload(r, typ, 0)
}

func readNBTPayload(r *bytes.Reader, typ byte, depth int) (any, error) {
	if depth > maxNBTDepth {
		return nil, fmt.Errorf("NBT nested deeper than %d", maxNBTDepth)
	}
	switch typ {
	case tagEnd:
		return nil, nil
	case tagByte:
		b, err := r.ReadByte()
		return int64(int8(b)), err
	case tagShort:
		var v int16
		err := binary.Read(r, binary.BigEndian, &v)
		return int64(v), err
	case tagInt:
		var v int32
		err := binary.Read(r, binary.BigEndian, &v)
		return int64(v), err
	case tagLong:
		var v int64
		err := binary.Read(r, binary.BigEndian, &v)
		return v, err
	case tagFloat:
		var v uint32
		err := binary.Read(r, binary.BigEndian, &v)
		return float64(math.Float32frombits(v)), err
	case tagDouble:
		var v uint64
		err := binary.Read(r, binary.BigEndian, &v)
		return math.Float64frombits(v), err
	case tagByteArray, tagIntArray, tagLongArray:
		n, err := nbtLength(r)
		if err != nil {
			return nil, err
		}
		size := map[byte]int{tagByteArray: 1, tagIntArray: 4, tagLongArray: 8}[typ]
		if n*size > r.Len() {
			return nil, fmt.Errorf("an NBT array of %d elements exceeds the %d bytes left", n, r.Len())
		}
		_, err = r.Seek(int64(n*size), io.SeekCurrent)
		return nil, err
	case tagString:
		return readNBTString(r)
	case tagList:
		elem, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		n, err := nbtLength(r)
		if err != nil {
			return nil, err
		}
		if n > r.Len() {
			return nil, fmt.Errorf("an NBT list of %d elements exceeds the %d bytes left", n, r.Len())
		}
		list := make([]any, 0, n)
		for range n {
			v, err := readNBTPayload(r, elem, depth+1)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		return list, nil
	case tagCompound:
		compound := map[string]any{}
		for {
			t, err := r.ReadByte()
			if err != nil {
				return nil, err
			}
			if t == tagEnd {
				return compound, nil
			}
			name, err := readNBTString(r)
			if err != nil {
				return nil, err
			}
			v, err := readNBTPayload(r, t, depth+1)
			if err != nil {
				return nil, err
			}
			compound[name] = v
		}
	}
	return nil, fmt.Errorf("unknown NBT type %d", typ)
}

func nbtLength(r *bytes.Reader) (int, error) {
	var n int32
	if err := binary.Read(r, binary.BigEndian, &n); err != nil {
		return 0, err
	}
	if n < 0 {
		return 0, fmt.Errorf("negative NBT length %d", n)
	}
	return int(n), nil
}

// readNBTString decodes Java's modified UTF-8: NUL as two bytes, and a
// character beyond the BMP as two three-byte surrogates.
func readNBTString(r *bytes.Reader) (string, error) {
	var n uint16
	if err := binary.Read(r, binary.BigEndian, &n); err != nil {
		return "", err
	}
	if int(n) > r.Len() {
		return "", fmt.Errorf("an NBT string of %d bytes exceeds the %d left", n, r.Len())
	}
	raw := make([]byte, n)
	if _, err := io.ReadFull(r, raw); err != nil {
		return "", err
	}
	units := make([]uint16, 0, len(raw))
	for i := 0; i < len(raw); {
		b := raw[i]
		switch {
		case b < 0x80:
			units = append(units, uint16(b))
			i++
		case b&0xe0 == 0xc0 && i+1 < len(raw):
			units = append(units, uint16(b&0x1f)<<6|uint16(raw[i+1]&0x3f))
			i += 2
		case b&0xf0 == 0xe0 && i+2 < len(raw):
			units = append(units, uint16(b&0x0f)<<12|uint16(raw[i+1]&0x3f)<<6|uint16(raw[i+2]&0x3f))
			i += 3
		default:
			return "", fmt.Errorf("malformed modified UTF-8 at byte %d", i)
		}
	}
	return string(utf16.Decode(units)), nil
}

// componentText flattens a text component to the strings a player would read
// in it. A translatable component, whose words the client looks up in its
// language file, reads as its key followed by its arguments in parentheses.
func componentText(v any) string {
	var b strings.Builder
	writeComponent(&b, v)
	return b.String()
}

func writeComponent(b *strings.Builder, v any) {
	switch c := v.(type) {
	case string:
		b.WriteString(c)
	case int64:
		b.WriteString(strconv.FormatInt(c, 10))
	case float64:
		b.WriteString(strconv.FormatFloat(c, 'g', -1, 64))
	case []any:
		for _, e := range c {
			writeComponent(b, e)
		}
	case map[string]any:
		// A list of mixed element types wraps each element in a compound
		// whose only key is empty.
		if inner, ok := c[""]; ok && len(c) == 1 {
			writeComponent(b, inner)
			return
		}
		if s, ok := c["text"].(string); ok {
			b.WriteString(s)
		}
		if key, ok := c["translate"].(string); ok {
			b.WriteString(key)
			if args, ok := c["with"].([]any); ok && len(args) > 0 {
				b.WriteByte('(')
				for i, a := range args {
					if i > 0 {
						b.WriteString(", ")
					}
					writeComponent(b, a)
				}
				b.WriteByte(')')
			}
		}
		for _, key := range []string{"keybind", "selector"} {
			if s, ok := c[key].(string); ok {
				b.WriteString(s)
			}
		}
		if score, ok := c["score"].(map[string]any); ok {
			if name, ok := score["name"].(string); ok {
				b.WriteString(name)
			}
		}
		if extra, ok := c["extra"].([]any); ok {
			writeComponent(b, extra)
		}
	}
}
