package adapters

import (
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

var (
	acwArg1Pattern          = regexp.MustCompile(`var\s+arg1\s*=\s*['"]([0-9a-fA-F]+)['"]`)
	acwMappingPattern       = regexp.MustCompile(`for\(var\s+[\w$]+\s*=\s*\[([^\x5d]+)\],\s*[\w$]+\s*=\s*[\w$]+\(\s*0x115\s*\)`)
	acwStringTablePattern   = regexp.MustCompile(`function\s+[\w$]+\s*\(\)\s*\{\s*var\s+[\w$]+\s*=\s*\[([^\x5d]*)\]`)
	acwStringLiteralPattern = regexp.MustCompile(`'([A-Za-z0-9+/=]*)'`)
)

// solveNewAPIACWScV2 只解析 MetaPi 所支持的 ACW 挑战数据，不执行上游脚本。
func solveNewAPIACWScV2(contentType string, body []byte) string {
	text := string(body)
	if !isNewAPIACWChallenge(contentType, text) {
		return ""
	}
	arg1Match := acwArg1Pattern.FindStringSubmatch(text)
	mappingMatch := acwMappingPattern.FindStringSubmatch(text)
	if len(arg1Match) != 2 || len(mappingMatch) != 2 {
		return ""
	}
	arg1 := strings.ToUpper(arg1Match[1])
	if len(arg1)%2 != 0 {
		return ""
	}
	arg1Bytes, err := hex.DecodeString(arg1)
	if err != nil || len(arg1Bytes) == 0 {
		return ""
	}

	mappingParts := strings.Split(mappingMatch[1], ",")
	if len(mappingParts) != len(arg1) {
		return ""
	}
	reordered := make([]byte, len(arg1))
	seen := make([]bool, len(arg1))
	for index, raw := range mappingParts {
		value := strings.TrimSpace(raw)
		var position int64
		if strings.HasPrefix(strings.ToLower(value), "0x") {
			position, err = strconv.ParseInt(value[2:], 16, 32)
		} else {
			position, err = strconv.ParseInt(value, 10, 32)
		}
		if err != nil || position < 1 || position > int64(len(arg1)) {
			return ""
		}
		sourceIndex := int(position - 1)
		if seen[sourceIndex] {
			return ""
		}
		reordered[index] = arg1[sourceIndex]
		seen[sourceIndex] = true
	}

	seed := parseACWXorSeed(text, len(arg1))
	if seed == "" {
		return ""
	}
	seedBytes, err := hex.DecodeString(seed)
	if err != nil || len(seedBytes) != len(arg1Bytes) {
		return ""
	}
	reorderedBytes, err := hex.DecodeString(string(reordered))
	if err != nil || len(reorderedBytes) != len(arg1Bytes) {
		return ""
	}
	for i := range arg1Bytes {
		reorderedBytes[i] ^= seedBytes[i]
	}
	return hex.EncodeToString(reorderedBytes)
}

// isNewAPIACWChallenge 通过挑战页特征收窄自动重试范围，避免误处理普通 403。
func isNewAPIACWChallenge(contentType, text string) bool {
	lowerText := strings.ToLower(text)
	hasChallengeContent := strings.Contains(strings.ToLower(contentType), "text/html") ||
		strings.Contains(lowerText, "acw_sc__v2") ||
		strings.Contains(lowerText, "cdn_sec_tc")
	if !hasChallengeContent {
		return false
	}
	return acwArg1Pattern.MatchString(text) && acwMappingPattern.MatchString(text)
}

// parseACWXorSeed 从混淆字符串表中解码唯一匹配长度的十六进制种子。
func parseACWXorSeed(text string, expectedLength int) string {
	tableMatch := acwStringTablePattern.FindStringSubmatch(text)
	if len(tableMatch) != 2 || expectedLength <= 0 {
		return ""
	}
	candidates := make(map[string]struct{})
	for _, match := range acwStringLiteralPattern.FindAllStringSubmatch(tableMatch[1], -1) {
		encoded := swapBase64LetterCase(match[1])
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			decoded, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(encoded, "="))
		}
		if err != nil {
			continue
		}
		value := string(decoded)
		if len(value) == expectedLength && isHexString(value) {
			candidates[strings.ToLower(value)] = struct{}{}
		}
	}
	if len(candidates) != 1 {
		return ""
	}
	for candidate := range candidates {
		return candidate
	}
	return ""
}

// swapBase64LetterCase 还原挑战字符串表使用的大小写互换 Base64 字母表。
func swapBase64LetterCase(value string) string {
	var result strings.Builder
	result.Grow(len(value))
	for _, char := range value {
		switch {
		case char >= 'a' && char <= 'z':
			result.WriteRune(char - ('a' - 'A'))
		case char >= 'A' && char <= 'Z':
			result.WriteRune(char + ('a' - 'A'))
		default:
			result.WriteRune(char)
		}
	}
	return result.String()
}

// isHexString 检查解码结果是否只包含十六进制字符。
func isHexString(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') && (char < 'A' || char > 'F') {
			return false
		}
	}
	return true
}

// mergeACWResponseCookies 将挑战响应下发的 Cookie 合并到下一次请求。
func mergeACWResponseCookies(cookieHeader string, response *http.Response) string {
	for _, cookie := range response.Cookies() {
		cookieHeader = upsertACWCookie(cookieHeader, cookie.Name, cookie.Value)
	}
	return cookieHeader
}

// upsertACWCookie 按名称更新 Cookie，保留用户提供的其他会话字段。
func upsertACWCookie(cookieHeader, name, value string) string {
	parts := strings.Split(cookieHeader, ";")
	result := make([]string, 0, len(parts)+1)
	replaced := false
	for _, part := range parts {
		part = strings.TrimSpace(part)
		equal := strings.IndexByte(part, '=')
		if equal > 0 && strings.TrimSpace(part[:equal]) == name {
			if !replaced {
				result = append(result, name+"="+value)
				replaced = true
			}
			continue
		}
		if part != "" {
			result = append(result, part)
		}
	}
	if !replaced {
		result = append(result, name+"="+value)
	}
	return strings.Join(result, "; ")
}
