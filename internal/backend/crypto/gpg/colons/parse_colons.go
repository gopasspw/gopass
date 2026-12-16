package colons

import (
	"bufio"
	"io"
	"regexp"
	"strings"

	"github.com/gopasspw/gopass/internal/backend/crypto/gpg"
	"github.com/gopasspw/gopass/pkg/debug"
)

var (
	// nolint:godot
	// John Doe (user) <john.doe@example.com>
	reUIDComment = regexp.MustCompile(`([^(<]+)\s+(\([^)]+\))\s+<([^>]+)>`)
	// nolint:godot
	// John Doe <john.doe@example.com>
	reUID = regexp.MustCompile(`([^(<]+)\s+<([^>]+)>`)
	// nolint:godot
	// John Doe (user)
	reUIDNoEmailComment = regexp.MustCompile(`([^(<]+)\s+(\([^)]+\))`)
)

// http://git.gnupg.org/cgi-bin/gitweb.cgi?p=gnupg.git;a=blob_plain;f=doc/DETAILS
// Fields:
// 0 - Type of record
//     Types:
//     pub - Public Key
//     crt - X.509 cert
//     crs - X.509 cert and private key
//     sub - Subkey (Secondary Key)
//     sec - Secret / Private Key
//     ssb - Secret Subkey
//     uid - User ID
//     uat - User attribute
//     sig - Signature
//     rev - Revocation Signature
//     fpr - Fingerprint (field 9)
//     pkd - Public Key Data
//     grp - Keygrip
//     rvk - Revocation KEy
//     tfs - TOFU stats
//     tru - Trust database info
//     spk - Signature subpacket
//     cfg - Configuration data
// 1 - Validity
// 2 - Key length
// 3 - Public Key Algo
// 4 - KeyID
// 5 - Creation Date (UTC)
// 6 - Expiration Date
// 7 - Cert S/N
// 8 - Ownertrust
// 9 - User-ID
// 10 - Sign. Class
// 11 - Key Caps.
// 12 - Issuer cert fp
// 13 - Flag
// 14 - S/N of a token
// 15 - Hash algo (2 - SHA-1, 8 - SHA-256)
// 16 - Curve Name

// Parse parses the `--with-colons` output format of GPG.
func Parse(reader io.Reader) gpg.KeyList {
	kl := make(gpg.KeyList, 0, 100)

	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	var cur gpg.Key
	var hasKey bool
	var inSubkey bool

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		fields := strings.Split(line, ":")

		switch fields[0] {
		case "pub", "sec":
			if len(fields) < 12 {
				continue
			}
			if hasKey && cur.Fingerprint != "" && cur.KeyLength > 0 {
				kl = append(kl, cur)
			}
			cur = parsePrimaryKeyRecord(fields)
			hasKey = true
			inSubkey = false
		case "sub", "ssb":
			if hasKey && parseSubKeyRecord(&cur, fields) {
				inSubkey = true
			}
		case "fpr":
			if hasKey {
				parseFPRRecord(&cur, inSubkey, fields)
			}
		case "uid":
			if hasKey {
				parseUIDRecord(&cur, fields)
			}
		}
	}

	if err := scanner.Err(); err != nil {
		debug.Log("failed to scan gpg --with-colons output: %s", err)
	}

	if hasKey && cur.Fingerprint != "" && cur.KeyLength > 0 {
		kl = append(kl, cur)
	}

	return kl
}

func parsePrimaryKeyRecord(fields []string) gpg.Key {
	validity := fields[1]
	if validity == "" && fields[0] == "sec" {
		validity = "u"
	}
	curve := ""
	if len(fields) > 16 {
		curve = fields[16]
	}

	return gpg.Key{
		KeyType:        fields[0],
		Validity:       validity,
		KeyLength:      parseInt(fields[2]),
		Algorithm:      fields[3],
		Curve:          curve,
		CreationDate:   parseTS(fields[5]),
		ExpirationDate: parseExpiryTS(fields[6]),
		Ownertrust:     fields[8],
		Identities:     make(map[string]gpg.Identity, 1),
		SubKeys:        make(map[string]struct{}, 1),
		Caps:           parseKeyCaps(fields[11]),
	}
}

func parseSubKeyRecord(cur *gpg.Key, fields []string) bool {
	if cur.SubKeys == nil || len(fields) < 12 {
		return false
	}
	cur.SubKeys[fields[4]] = struct{}{}
	validity := fields[1]
	if validity == "" && fields[0] == "ssb" {
		validity = "u"
	}
	curve := ""
	if len(fields) > 16 {
		curve = fields[16]
	}
	cur.SubKeyList = append(cur.SubKeyList, gpg.SubKey{
		KeyID:          fields[4],
		KeyLength:      parseInt(fields[2]),
		Algorithm:      fields[3],
		Curve:          curve,
		Validity:       validity,
		CreationDate:   parseTS(fields[5]),
		ExpirationDate: parseExpiryTS(fields[6]),
		Caps:           parseSubKeyCaps(fields[11]),
	})

	return true
}

func parseFPRRecord(cur *gpg.Key, inSubkey bool, fields []string) {
	if cur.SubKeys == nil || len(fields) < 10 {
		return
	}
	if !inSubkey && cur.Fingerprint == "" {
		cur.Fingerprint = fields[9]

		return
	}
	if inSubkey && len(cur.SubKeyList) > 0 {
		last := &cur.SubKeyList[len(cur.SubKeyList)-1]
		if last.Fingerprint == "" {
			last.Fingerprint = fields[9]
			cur.SubKeys[fields[9]] = struct{}{}
		}
	}
}

func parseUIDRecord(cur *gpg.Key, fields []string) {
	if cur.Identities == nil || len(fields) < 10 {
		return
	}
	// Ignore revoked, expired, or invalid UIDs so they cannot be selected as the
	// key's primary identity.
	switch fields[1] {
	case "r", "e", "i":
		return
	}
	sn := fields[7]
	cur.Identities[sn] = parseColonIdentity(fields)
}

func parseKeyCaps(field string) gpg.Capabilities {
	keycaps := gpg.Capabilities{}

	if strings.Contains(field, "S") {
		keycaps.Sign = true
	}

	if strings.Contains(field, "E") {
		keycaps.Encrypt = true
	}

	if strings.Contains(field, "C") {
		keycaps.Certify = true
	}

	if strings.Contains(field, "A") {
		keycaps.Authentication = true
	}

	if strings.Contains(field, "D") {
		keycaps.Deactivated = true
	}

	return keycaps
}

// parseSubKeyCaps parses the capability field (field 11) of a sub/ssb record.
// Per GnuPG doc/DETAILS, individual key/subkey capabilities use lowercase
// letters (e, s, c, a), while uppercase letters are used on primary keys to
// summarize the key and all its subkeys.
func parseSubKeyCaps(field string) gpg.Capabilities {
	keycaps := gpg.Capabilities{}

	if strings.ContainsAny(field, "sS") {
		keycaps.Sign = true
	}

	if strings.ContainsAny(field, "eE") {
		keycaps.Encrypt = true
	}

	if strings.ContainsAny(field, "cC") {
		keycaps.Certify = true
	}

	if strings.ContainsAny(field, "aA") {
		keycaps.Authentication = true
	}

	if strings.Contains(field, "D") {
		keycaps.Deactivated = true
	}

	return keycaps
}

func parseColonIdentity(fields []string) gpg.Identity {
	if len(fields) < 10 {
		return gpg.Identity{}
	}

	for i, f := range fields {
		fields[i] = unescapeColonField(f)
	}

	id := fields[9]
	ni := gpg.Identity{
		UID:            id,
		Name:           id,
		CreationDate:   parseTS(fields[5]),
		ExpirationDate: parseExpiryTS(fields[6]),
	}

	if reUIDComment.MatchString(id) {
		if m := reUIDComment.FindStringSubmatch(id); len(m) > 3 {
			ni.Name = m[1]
			ni.Comment = strings.Trim(m[2], "()")
			ni.Email = m[3]

			return ni
		}
	}

	if reUIDNoEmailComment.MatchString(id) {
		if m := reUIDNoEmailComment.FindStringSubmatch(id); len(m) > 2 {
			ni.Name = m[1]
			ni.Comment = strings.Trim(m[2], "()")
		}

		return ni
	}

	if reUID.MatchString(id) {
		if m := reUID.FindStringSubmatch(id); len(m) > 2 {
			ni.Name = m[1]
			ni.Email = m[2]

			return ni
		}
	}

	return ni
}
