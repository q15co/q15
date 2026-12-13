package secret

import (
	"bytes"
	"encoding/base64"
	"regexp"
	"strings"
)

// Minimum lengths include the prefix and delimiter. Use one lookup per
// candidate rather than scanning the text again for each key family.
var minimumLength = map[string]int{
	"ghp_": 16, "ghs_": 16, "gho_": 16, "ghu_": 16, "ghr_": 16, "github_": 24,
	"glpat-": 25, "glrt-": 25, "glft-": 25, "gldt-": 25, "glcbt-": 25, "glffct-": 25,
	"glimt-": 25, "glagent-": 25, "gloas-": 25, "glptt-": 25, "glsoat-": 25,
	"npm_": 40, "pypi-": 48, "rubygems_": 40, "CLOJARS_": 40,
	"glsa_": 36, "glc_": 32, "dop_": 64, "doo_": 64, "dor_": 64, "pul-": 40,
	"pscale_": 40, "hvs.": 24, "hvb.": 32, "SG.": 48, "xkeysib-": 60,
	"sk-": 15, "sk_": 18, "rk_": 18, "pplx-": 40, "ntn_": 40, "sq0atp-": 28,
	"shpat_": 32, "shpca_": 32, "shppa_": 32, "shpss_": 32, "sntrys_": 60,
	"xoxb-": 17, "xoxa-": 13, "xoxr-": 13, "xoxp-": 17, "xoxs-": 17, "xoxo-": 17, "xoxe-": 60,
	"xapp-": 60, "xoxe.": 64, "shippo_": 40, "duffel_": 40, "pnu_": 40,
	"rdme_": 60, "fo1_": 40, "fm1a_": 40, "fm1r_": 40, "fm2_": 40, "ops_": 40, "A3-": 39, "AGE-": 70,
	"FLWSECK_": 25, "FLWPUBK_": 40, "fio-": 40, "bedrock-": 40, "API-": 30,
	"sha256~": 50, "ico-": 36, "pat.": 64, "sat.": 64, "dp.": 40, "sc_": 60,
}

// Combine formats once so every candidate goes through a single anchored match.
var fixedKey = regexp.MustCompile(`^(?:` + strings.Join([]string{
	`(?:AKIA|ASIA|ABIA|ACCA)[A-Z0-9]{16}`,
	`SK[[:xdigit:]]{32}`,
	`4b1d[\w-]{38}`,
	`[\w.~-]{4}Q~[\w.~-]{31,}`,
	`GR1348941[\w-]{20}`,
	`s\.[[:alnum:]]{24}`,
	`(?:hf|api_org)_[[:alpha:]]{34}`,
	`sntryu_[[:xdigit:]]{64}`,
	`sgp_(?:(?:local|[[:xdigit:]]{16})_)?[[:xdigit:]]{40}`,
	`sm_[pas]at_[[:alnum:]]{16}`,
	`lin_api_[\w-]{32,}`,
	`v1\.0-[[:xdigit:]]{24}-[[:xdigit:]]{146}`,
	`tk-us-[\w-]{48,}`,
	`xoxa-2-[0-9]{9,}`,
}, "|") + `)(?:$|\.)`)

func providerKey(text []byte, end int) bool {
	value := text[:end]
	if end >= 16 && (fixedKey.Match(value) || hasKeySignature(value)) {
		return true
	}

	i := bytes.IndexAny(value[:min(end, 13)], "_-.~")
	if i < 1 {
		return false
	}
	n, ok := minimumLength[string(value[:i+1])]
	if !ok {
		return false
	}
	// Some formats include Base64 symbols that also delimit URL path components
	// or form fields. Extend only known prefixes and stop at the required size.
	for end < n && end < len(text) && (tokenByte(text[end]) || text[end] == '/' || text[end] == '=' || text[end] == '+') {
		end++
	}
	return end >= n && varied(text[i+1:end])
}

func hasKeySignature(value []byte) bool {
	if len(value) < 20 {
		return false
	}
	switch string(value[:4]) {
	case "LTAI", "ATAT", "EAAC", "EAAM", "EAAA",
		"HRKU", "PMAK", "dapi", "p8e-", "s-s4", "dt0c", "AKCp":
		return varied(value)
	case "cmVm":
		return len(value) >= 64 && varied(value)
	case "ZXlK":
		// A second layer of Base64 around JSON also starts with ZXlK.
		// Require a compact token separator in the decoded value.
		var decoded [8192]byte
		n, _ := base64.RawStdEncoding.Decode(decoded[:], value[:min(len(value), len(decoded))])
		return bytes.Contains(decoded[:n], []byte(".ey"))
	case "AIza":
		return len(value) >= 39 && varied(value)
	case "ABSK":
		return bytes.HasPrefix(value, []byte("ABSKQmV"))
	case "EZAK", "EZTK":
		return len(value) >= 58 && varied(value)
	case "eyJr":
		return len(value) >= 78 && bytes.HasPrefix(value, []byte("eyJrIjoi"))
	}
	return bytes.Contains(value, []byte(".atlasv1.")) || bytes.HasSuffix(value, []byte("_mmk"))
}
