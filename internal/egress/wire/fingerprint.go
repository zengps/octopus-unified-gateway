package wire

// The admin egress page shows the TLS shape a persona channel actually sends.
// A profile catalog entry stores the captured ClientHello as hex; these
// functions turn that hex into the JA3 and JA4 fingerprints the page displays,
// so the value shown is computed from the capture rather than copied from a
// note. Both fingerprints read one parsed ClientHello: splitting the parse in
// two would let JA3 and JA4 disagree about the same hello.

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Fingerprint is the TLS client shape of one ClientHello: the JA3 string and
// digest, the JA4 fingerprint, the ALPN protocols it offers and whether it
// carries SNI.
type Fingerprint struct {
	JA3String string   `json:"ja3_string"`
	JA3       string   `json:"ja3"` // lowercase MD5 of JA3String
	JA4       string   `json:"ja4"`
	Version   uint16   `json:"version"`
	ALPN      []string `json:"alpn"`
	SNI       bool     `json:"sni"`
}

// FingerprintHex decodes a hex ClientHello (as stored in a profile catalog
// entry) and returns its fingerprints. Whitespace and ":" separators are
// tolerated so a value pasted from a capture tool still parses.
func FingerprintHex(clientHelloHex string) (Fingerprint, error) {
	cleaned := strings.NewReplacer(" ", "", "\t", "", "\r", "", "\n", "", ":", "").Replace(strings.TrimSpace(clientHelloHex))
	raw, err := hex.DecodeString(cleaned)
	if err != nil {
		return Fingerprint{}, fmt.Errorf("wire: ClientHello is not hex: %w", err)
	}
	return fingerprintHello(raw)
}

// FingerprintHello is FingerprintHex for a ClientHello already in bytes: a
// whole handshake record or the bare handshake message, either is accepted.
func FingerprintHello(clientHello []byte) (Fingerprint, error) {
	return fingerprintHello(clientHello)
}

func fingerprintHello(clientHello []byte) (Fingerprint, error) {
	hello, err := parseClientHello(clientHello)
	if err != nil {
		return Fingerprint{}, err
	}
	return Fingerprint{
		JA3String: ja3String(hello),
		JA3:       ja3Digest(ja3String(hello)),
		JA4:       ja4String(hello),
		Version:   hello.version,
		ALPN:      append([]string(nil), hello.alpn...),
		SNI:       hello.sni,
	}, nil
}

// JA3 computes the JA3 string and lowercase MD5 digest for a TLS ClientHello
// handshake message. A complete TLS handshake record is also accepted.
func JA3(clientHello []byte) (string, string, error) {
	hello, err := parseClientHello(clientHello)
	if err != nil {
		return "", "", err
	}
	text := ja3String(hello)
	return text, ja3Digest(text), nil
}

// JA4 computes the JA4 TLS Client fingerprint. The hello is TLS over TCP, so
// the transport character is always "t".
func JA4(clientHello []byte) (string, error) {
	hello, err := parseClientHello(clientHello)
	if err != nil {
		return "", err
	}
	return ja4String(hello), nil
}

// clientHello is one ClientHello in the units the fingerprints read. GREASE
// values are already removed from every list: both JA3 and JA4 ignore them.
type clientHello struct {
	version             uint16   // legacy version from the hello body
	supportedVersions   []uint16 // extension 43, in wire order
	ciphers             []uint16 // in wire order, GREASE dropped
	extensions          []uint16 // in wire order, GREASE dropped
	curves              []uint16 // extension 10, GREASE dropped
	pointFormats        []uint8  // extension 11
	signatureAlgorithms []uint16 // extension 13, GREASE dropped
	alpn                []string // extension 16
	sni                 bool     // extension 0 is present
}

func parseClientHello(input []byte) (clientHello, error) {
	var out clientHello
	hello, err := normalizeClientHello(input)
	if err != nil {
		return out, err
	}
	if len(hello) < 4 || hello[0] != 1 {
		return out, errors.New("wire: not a ClientHello handshake")
	}
	if messageLen := int(hello[1])<<16 | int(hello[2])<<8 | int(hello[3]); messageLen != len(hello)-4 {
		return out, errors.New("wire: ClientHello length mismatch")
	}
	body := hello[4:]
	if len(body) < 2+32+1 {
		return out, errors.New("wire: truncated ClientHello")
	}

	out.version = binary.BigEndian.Uint16(body[:2])
	offset := 2 + 32

	sessionIDLen := int(body[offset])
	offset++
	if offset+sessionIDLen > len(body) {
		return out, errors.New("wire: truncated session ID")
	}
	offset += sessionIDLen

	if offset+2 > len(body) {
		return out, errors.New("wire: truncated cipher suites")
	}
	cipherLen := int(binary.BigEndian.Uint16(body[offset : offset+2]))
	offset += 2
	if cipherLen%2 != 0 || offset+cipherLen > len(body) {
		return out, errors.New("wire: invalid cipher suites")
	}
	out.ciphers = withoutGREASE(helloUint16Raw(body[offset : offset+cipherLen]))
	offset += cipherLen

	if offset+1 > len(body) {
		return out, errors.New("wire: truncated compression methods")
	}
	compressionLen := int(body[offset])
	offset++
	if offset+compressionLen > len(body) {
		return out, errors.New("wire: truncated compression methods")
	}
	offset += compressionLen

	// A ClientHello with compression methods only (no extensions) is legal:
	// TLS 1.0 clients send one, and JA3 then has an empty extension field.
	if offset == len(body) {
		return out, nil
	}
	if offset+2 > len(body) {
		return out, errors.New("wire: truncated extensions")
	}
	extensionsLen := int(binary.BigEndian.Uint16(body[offset : offset+2]))
	offset += 2
	if offset+extensionsLen != len(body) {
		return out, errors.New("wire: invalid extensions length")
	}

	end := offset + extensionsLen
	for offset < end {
		if offset+4 > end {
			return out, errors.New("wire: truncated extension")
		}
		extensionID := binary.BigEndian.Uint16(body[offset : offset+2])
		extensionLen := int(binary.BigEndian.Uint16(body[offset+2 : offset+4]))
		offset += 4
		if offset+extensionLen > end {
			return out, errors.New("wire: truncated extension body")
		}
		extensionBody := body[offset : offset+extensionLen]
		offset += extensionLen
		if isGREASE(extensionID) {
			continue
		}
		out.extensions = append(out.extensions, extensionID)

		switch extensionID {
		case 0:
			out.sni = true
		case 10:
			vectors, err := helloUint16VectorChecked(extensionBody)
			if err != nil {
				return out, fmt.Errorf("wire: supported groups: %w", err)
			}
			out.curves = withoutGREASE(vectors)
		case 11:
			values, err := helloByteVector(extensionBody)
			if err != nil {
				return out, fmt.Errorf("wire: point formats: %w", err)
			}
			out.pointFormats = values
		case 13:
			vectors, err := helloUint16VectorChecked(extensionBody)
			if err != nil {
				return out, fmt.Errorf("wire: signature algorithms: %w", err)
			}
			out.signatureAlgorithms = withoutGREASE(vectors)
		case 16:
			values, err := helloALPN(extensionBody)
			if err != nil {
				return out, fmt.Errorf("wire: ALPN: %w", err)
			}
			out.alpn = values
		case 43:
			values, err := helloSupportedVersions(extensionBody)
			if err != nil {
				return out, fmt.Errorf("wire: supported versions: %w", err)
			}
			out.supportedVersions = withoutGREASE(values)
		}
	}
	return out, nil
}

// ja3String joins the five JA3 fields with commas and each field's values with
// dashes. An absent extension field stays empty (JA3 has no placeholder).
func ja3String(hello clientHello) string {
	return strings.Join([]string{
		strconv.Itoa(int(hello.version)),
		joinHelloUint16(hello.ciphers),
		joinHelloUint16(hello.extensions),
		joinHelloUint16(hello.curves),
		joinHelloUint8(hello.pointFormats),
	}, ",")
}

func ja3Digest(ja3 string) string {
	digest := md5.Sum([]byte(ja3))
	return hex.EncodeToString(digest[:])
}

// ja4String builds t{version}{sni}{ciphers}{extensions}{alpn}_{cipher hash}_{extension hash}
// exactly as the FoxIO JA4 specification defines it.
func ja4String(hello clientHello) string {
	first := "t" +
		ja4Version(hello) +
		ja4SNI(hello.sni) +
		ja4Count(len(hello.ciphers)) +
		ja4Count(len(hello.extensions)) +
		ja4ALPN(hello.alpn)
	return strings.Join([]string{first, ja4Ciphers(hello.ciphers), ja4Extensions(hello)}, "_")
}

// ja4Version is the highest supported version (extension 43) when offered, and
// the hello body's legacy version otherwise.
func ja4Version(hello clientHello) string {
	if len(hello.supportedVersions) > 0 {
		highest := hello.supportedVersions[0]
		for _, value := range hello.supportedVersions[1:] {
			if value > highest {
				highest = value
			}
		}
		return ja4VersionCode(highest)
	}
	return ja4VersionCode(hello.version)
}

func ja4VersionCode(version uint16) string {
	switch version {
	case 0x0304:
		return "13"
	case 0x0303:
		return "12"
	case 0x0302:
		return "11"
	case 0x0301:
		return "10"
	case 0x0300:
		return "s3"
	case 0x0002:
		return "s2"
	case 0xfeff:
		return "d1"
	case 0xfefd:
		return "d2"
	case 0xfefc:
		return "d3"
	default:
		return "00"
	}
}

func ja4SNI(sni bool) string {
	if sni {
		return "d"
	}
	return "i"
}

// ja4Count is the two-character list length; anything above 99 reads "99".
func ja4Count(count int) string {
	if count > 99 {
		return "99"
	}
	return fmt.Sprintf("%02d", count)
}

// ja4ALPN takes the first and last ASCII alphanumeric characters of the first
// offered protocol. When either is not alphanumeric the first and last
// characters of the protocol's hex form are used instead, as the spec says.
func ja4ALPN(alpn []string) string {
	if len(alpn) == 0 || alpn[0] == "" {
		return "00"
	}
	protocol := alpn[0]
	first, last := protocol[0], protocol[len(protocol)-1]
	if isASCIIAlphanumeric(first) && isASCIIAlphanumeric(last) {
		return string([]byte{first, last})
	}
	encoded := hex.EncodeToString([]byte(protocol))
	return string([]byte{encoded[0], encoded[len(encoded)-1]})
}

func isASCIIAlphanumeric(value byte) bool {
	return value >= '0' && value <= '9' || value >= 'A' && value <= 'Z' || value >= 'a' && value <= 'z'
}

// ja4Ciphers is the truncated SHA-256 of the cipher list sorted by hex value,
// four lowercase hex characters per entry, comma separated.
func ja4Ciphers(ciphers []uint16) string {
	if len(ciphers) == 0 {
		return "000000000000"
	}
	values := make([]string, 0, len(ciphers))
	for _, cipher := range ciphers {
		values = append(values, fmt.Sprintf("%04x", cipher))
	}
	sort.Strings(values)
	return ja4Hash(strings.Join(values, ","))
}

// ja4Extensions hashes the extension list (SNI and ALPN excluded, since JA4's
// first field already carries them) followed by the signature algorithms in
// the order they appeared.
func ja4Extensions(hello clientHello) string {
	values := make([]string, 0, len(hello.extensions))
	for _, extension := range hello.extensions {
		if extension == 0 || extension == 16 {
			continue
		}
		values = append(values, fmt.Sprintf("%04x", extension))
	}
	if len(values) == 0 {
		return "000000000000"
	}
	sort.Strings(values)
	text := strings.Join(values, ",")
	if len(hello.signatureAlgorithms) > 0 {
		algorithms := make([]string, 0, len(hello.signatureAlgorithms))
		for _, algorithm := range hello.signatureAlgorithms {
			algorithms = append(algorithms, fmt.Sprintf("%04x", algorithm))
		}
		text += "_" + strings.Join(algorithms, ",")
	}
	return ja4Hash(text)
}

func ja4Hash(text string) string {
	digest := sha256.Sum256([]byte(text))
	return hex.EncodeToString(digest[:])[:12]
}

// helloUint16Raw reads a bare list of uint16 values. The cipher suite list has
// already been bounded by its own length field, so it is read without one.
func helloUint16Raw(body []byte) []uint16 {
	out := make([]uint16, 0, len(body)/2)
	for offset := 0; offset+2 <= len(body); offset += 2 {
		out = append(out, binary.BigEndian.Uint16(body[offset:offset+2]))
	}
	return out
}

// helloUint16VectorChecked reads a length-prefixed uint16 list and rejects a
// length that does not match the bytes present.
func helloUint16VectorChecked(body []byte) ([]uint16, error) {
	if len(body) < 2 {
		return nil, errors.New("truncated vector")
	}
	length := int(binary.BigEndian.Uint16(body[:2]))
	if length%2 != 0 || length+2 != len(body) {
		return nil, errors.New("invalid vector length")
	}
	out := make([]uint16, 0, length/2)
	for offset := 2; offset < len(body); offset += 2 {
		out = append(out, binary.BigEndian.Uint16(body[offset:offset+2]))
	}
	return out, nil
}

func helloByteVector(body []byte) ([]byte, error) {
	if len(body) < 1 {
		return nil, errors.New("truncated vector")
	}
	length := int(body[0])
	if length+1 != len(body) {
		return nil, errors.New("invalid vector length")
	}
	return body[1:], nil
}

// helloSupportedVersions reads extension 43: a uint8-prefixed uint16 list.
func helloSupportedVersions(body []byte) ([]uint16, error) {
	if len(body) < 1 {
		return nil, errors.New("truncated vector")
	}
	length := int(body[0])
	if length%2 != 0 || length+1 != len(body) {
		return nil, errors.New("invalid vector length")
	}
	out := make([]uint16, 0, length/2)
	for offset := 1; offset < len(body); offset += 2 {
		out = append(out, binary.BigEndian.Uint16(body[offset:offset+2]))
	}
	return out, nil
}

// helloALPN reads extension 16: a uint16-prefixed list of uint8-prefixed
// protocol names.
func helloALPN(body []byte) ([]string, error) {
	if len(body) < 2 {
		return nil, errors.New("truncated vector")
	}
	length := int(binary.BigEndian.Uint16(body[:2]))
	if length+2 != len(body) {
		return nil, errors.New("invalid vector length")
	}
	var out []string
	for offset := 2; offset < len(body); {
		size := int(body[offset])
		offset++
		if size == 0 || offset+size > len(body) {
			return nil, errors.New("invalid protocol name")
		}
		out = append(out, string(body[offset:offset+size]))
		offset += size
	}
	return out, nil
}

func withoutGREASE(values []uint16) []uint16 {
	out := make([]uint16, 0, len(values))
	for _, value := range values {
		if !isGREASE(value) {
			out = append(out, value)
		}
	}
	return out
}

func joinHelloUint16(values []uint16) string {
	if len(values) == 0 {
		return ""
	}
	parts := make([]string, 0, len(values))
	for _, value := range values {
		parts = append(parts, strconv.Itoa(int(value)))
	}
	return strings.Join(parts, "-")
}

func joinHelloUint8(values []uint8) string {
	if len(values) == 0 {
		return ""
	}
	parts := make([]string, 0, len(values))
	for _, value := range values {
		parts = append(parts, strconv.Itoa(int(value)))
	}
	return strings.Join(parts, "-")
}