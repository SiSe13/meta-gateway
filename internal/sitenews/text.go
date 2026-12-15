package sitenews

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// 部分站点将 UTF-8 字节按 Latin-1 或 Windows-1252 读成字符，再写入 JSON。
// 只替换能还原为完整字符的片段，且必须还原出汉字，避免误改正常西文。
func repairAnnouncementText(text string) string {
	var out strings.Builder
	last := 0
	hasHan := false
	for i, lead := range text {
		if lead < 0xe0 || lead > 0xf4 {
			continue
		}
		r, size := decodeAnnouncementRune(text[i:])
		if size == 0 {
			continue
		}
		// “Café…” 的结尾也能凑成一个汉字。孤立的可打印片段缺乏证据，保留原文。
		end := i + size
		if (i == 0 || i != last) && !strings.ContainsFunc(text[i:end], unicode.IsControl) {
			if _, next := decodeAnnouncementRune(text[end:]); next == 0 {
				continue
			}
		}
		hasHan = hasHan || unicode.Is(unicode.Han, r)
		out.WriteString(text[last:i])
		out.WriteRune(r)
		last = end
	}
	if !hasHan {
		return text
	}
	out.WriteString(text[last:])
	return out.String()
}

// Windows-1252 与 Latin-1 仅在 0x80–0x9f 之间有差异，未定义的位置保留原字节。
var windows1252 = []rune("€\u0081‚ƒ„…†‡ˆ‰Š‹Œ\u008dŽ\u008f\u0090‘’“”•–—˜™š›œ\u009džŸ")

func decodeAnnouncementRune(text string) (rune, int) {
	lead, size := utf8.DecodeRuneInString(text)
	// 汉字、中文标点和表情的 UTF-8 编码均为 3 或 4 字节。
	if lead < 0xe0 || lead > 0xf4 {
		return utf8.RuneError, 0
	}
	var buf [utf8.UTFMax]byte
	buf[0] = byte(lead)
	length := 3
	if lead >= 0xf0 {
		length = 4
	}
	for n := 1; n < length; n++ {
		r, width := utf8.DecodeRuneInString(text[size:])
		if r >= 0x80 && r <= 0xbf {
			buf[n] = byte(r)
		} else if index := slices.Index(windows1252, r); index >= 0 {
			buf[n] = 0x80 + byte(index)
		} else {
			return utf8.RuneError, 0
		}
		size += width
	}
	decoded, _ := utf8.DecodeRune(buf[:length])
	if decoded == utf8.RuneError || !unicode.IsPrint(decoded) {
		return utf8.RuneError, 0
	}
	return decoded, size
}
