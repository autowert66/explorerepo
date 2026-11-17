package builtins

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/autowert66/explorerepo/internal/object"
)

// logDate is a resolved --date mode, following git's date format names.
type logDate struct {
	mode  string // default, short, iso, iso-strict, rfc, relative, raw, unix
	local bool   // -local: use the machine's timezone instead of the commit's
}

// parseLogDate resolves a --date value. It reports false for a name git does
// not know, so the caller can reject it.
func parseLogDate(v string) (logDate, bool) {
	local := false
	if rest, ok := strings.CutSuffix(v, "-local"); ok {
		local, v = true, rest
	}
	if v == "local" { // historical alias for default-local
		return logDate{mode: "default", local: true}, true
	}
	switch v {
	case "default":
		return logDate{mode: "default", local: local}, true
	case "short":
		return logDate{mode: "short", local: local}, true
	case "iso", "iso8601":
		return logDate{mode: "iso", local: local}, true
	case "iso-strict", "iso8601-strict":
		return logDate{mode: "iso-strict", local: local}, true
	case "rfc", "rfc2822":
		return logDate{mode: "rfc", local: local}, true
	case "relative":
		return logDate{mode: "relative"}, true
	case "raw":
		return logDate{mode: "raw", local: local}, true
	case "unix":
		return logDate{mode: "unix"}, true
	}
	return logDate{}, false
}

// tzNumber renders a zone offset the way git stores it: +HHMM as an integer
// (+0200 is 200, -0530 is -530).
func tzNumber(t time.Time) int {
	_, off := t.Zone()
	sign := 1
	if off < 0 {
		sign, off = -1, -off
	}
	return sign * ((off/3600)*100 + (off%3600)/60)
}

// tzText formats git's numeric zone for output ("+0200").
func tzText(tz int) string {
	sign := "+"
	if tz < 0 {
		sign, tz = "-", -tz
	}
	return fmt.Sprintf("%s%02d%02d", sign, tz/100, tz%100)
}

// isoStrictDate is git's iso-strict form: "Z" at UTC, else a colon offset.
func isoStrictDate(t time.Time) string {
	if _, off := t.Zone(); off == 0 {
		return t.Format("2006-01-02T15:04:05") + "Z"
	}
	return t.Format("2006-01-02T15:04:05-07:00")
}

// formatLogDate renders t in the given date mode. now is used by relative.
func formatLogDate(t time.Time, d logDate, now time.Time) string {
	switch d.mode {
	case "unix":
		return strconv.FormatInt(t.Unix(), 10)
	case "relative":
		return relativeLogDate(t, now)
	}
	if d.local {
		t = t.In(time.Local)
	}
	switch d.mode {
	case "short":
		return t.Format("2006-01-02")
	case "iso":
		return t.Format("2006-01-02 15:04:05 ") + tzText(tzNumber(t))
	case "iso-strict":
		return isoStrictDate(t)
	case "rfc":
		return t.Format("Mon, 2 Jan 2006 15:04:05 ") + tzText(tzNumber(t))
	case "raw":
		return strconv.FormatInt(t.Unix(), 10) + " " + tzText(tzNumber(t))
	default:
		// git hides the zone in the normal form when it is local
		// (show_date_normal: hide.tz = local || tz == human_tz).
		if d.local {
			return t.Format("Mon Jan 2 15:04:05 2006")
		}
		return t.Format("Mon Jan 2 15:04:05 2006 ") + tzText(tzNumber(t))
	}
}

// relativeLogDate reproduces git's show_date_relative ("2 days ago").
func relativeLogDate(t, now time.Time) string {
	plural := func(n int64, unit string) string {
		if n == 1 {
			return fmt.Sprintf("%d %s", n, unit)
		}
		return fmt.Sprintf("%d %ss", n, unit)
	}
	diff := now.Unix() - t.Unix()
	if diff < 0 {
		return "in the future"
	}
	if diff < 90 {
		return plural(diff, "second") + " ago"
	}
	if diff = (diff + 30) / 60; diff < 90 {
		return plural(diff, "minute") + " ago"
	}
	if diff = (diff + 30) / 60; diff < 36 {
		return plural(diff, "hour") + " ago"
	}
	if diff = (diff + 12) / 24; diff < 14 {
		return plural(diff, "day") + " ago"
	}
	if diff < 70 {
		return plural((diff+3)/7, "week") + " ago"
	}
	if diff < 365 {
		return plural((diff+15)/30, "month") + " ago"
	}
	if diff < 1825 {
		total := (diff*12*2 + 365) / (365 * 2)
		years, months := total/12, total%12
		if months != 0 {
			return plural(years, "year") + ", " + plural(months, "month") + " ago"
		}
		return plural(years, "year") + " ago"
	}
	return plural((diff+183)/365, "year") + " ago"
}

// splitSig splits a "Name <email>" identity.
func splitSig(sig string) (name, email string) {
	lt := strings.LastIndexByte(sig, '<')
	if lt < 0 {
		return strings.TrimSpace(sig), ""
	}
	name = strings.TrimSpace(sig[:lt])
	rest := sig[lt+1:]
	if gt := strings.IndexByte(rest, '>'); gt >= 0 {
		email = rest[:gt]
	} else {
		email = rest
	}
	return name, email
}

// emailLocal is the part of an address before the '@' (git's %al/%cl).
func emailLocal(email string) string {
	if i := strings.IndexByte(email, '@'); i >= 0 {
		return email[:i]
	}
	return email
}

func isBlankLogLine(s string) bool { return strings.Trim(s, " \t\r") == "" }

// messageParts splits a raw commit message into its subject and body the way
// git's parse_commit_message does: the subject joins the first paragraph's
// lines with spaces, and the body is the raw remainder after the blank line.
func messageParts(msg string) (subject, body string) {
	lines := strings.Split(msg, "\n")
	i := 0
	for i < len(lines) && isBlankLogLine(lines[i]) {
		i++
	}
	var subj []string
	for i < len(lines) && !isBlankLogLine(lines[i]) {
		subj = append(subj, strings.TrimRight(lines[i], " \t\r"))
		i++
	}
	for i < len(lines) && isBlankLogLine(lines[i]) {
		i++
	}
	return strings.Join(subj, " "), strings.Join(lines[i:], "\n")
}

// subjectLine is the first line of the subject paragraph, which is what git's
// %f sanitizes (not the whole joined subject %s shows).
func subjectLine(msg string) string {
	lines := strings.Split(msg, "\n")
	i := 0
	for i < len(lines) && isBlankLogLine(lines[i]) {
		i++
	}
	if i >= len(lines) {
		return ""
	}
	return lines[i]
}

func isTitleChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
		c >= '0' && c <= '9' || c == '.' || c == '_'
}

// sanitizeSubject reproduces git's format_sanitized_subject (the %f placeholder).
func sanitizeSubject(s string) string {
	var b strings.Builder
	space := 2
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isTitleChar(c) {
			if space == 1 {
				b.WriteByte('-')
			}
			space = 0
			b.WriteByte(c)
			if c == '.' {
				for i+1 < len(s) && s[i+1] == '.' {
					i++
				}
			}
		} else {
			space |= 1
		}
	}
	return strings.TrimRight(b.String(), ".-")
}

// abbrevOID is git's default abbreviated object id length.
func abbrevOID(o object.OID) string {
	s := o.String()
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

func joinOIDs(oids []object.OID, abbrev bool) string {
	parts := make([]string, len(oids))
	for i, o := range oids {
		if abbrev {
			parts[i] = abbrevOID(o)
		} else {
			parts[i] = o.String()
		}
	}
	return strings.Join(parts, " ")
}

// logView is one commit as the formatter needs it.
type logView struct {
	oid  object.OID
	ci   *object.CommitInfo
	dec  []deco
	head string
}

// renderLogFormat expands a --format template for one commit, following
// git's pretty format. Unknown placeholders are copied through verbatim, as
// git does; %C color directives are accepted and ignored.
func (e *Env) renderLogFormat(tmpl string, v logView, d logDate, now time.Time) string {
	var b strings.Builder
	date := func(t time.Time) { b.WriteString(formatLogDate(t, d, now)) }
	for i := 0; i < len(tmpl); i++ {
		if tmpl[i] != '%' {
			b.WriteByte(tmpl[i])
			continue
		}
		i++
		if i >= len(tmpl) {
			b.WriteByte('%')
			break
		}
		switch c := tmpl[i]; c {
		case 'H':
			b.WriteString(v.oid.String())
		case 'h':
			b.WriteString(abbrevOID(v.oid))
		case 'T':
			b.WriteString(v.ci.Tree.String())
		case 't':
			b.WriteString(abbrevOID(v.ci.Tree))
		case 'P':
			b.WriteString(joinOIDs(v.ci.Parents, false))
		case 'p':
			b.WriteString(joinOIDs(v.ci.Parents, true))
		case 's':
			s, _ := messageParts(v.ci.Message)
			b.WriteString(s)
		case 'f':
			b.WriteString(sanitizeSubject(subjectLine(v.ci.Message)))
		case 'b':
			_, body := messageParts(v.ci.Message)
			b.WriteString(body)
		case 'B':
			b.WriteString(v.ci.Message)
		case 'd':
			b.WriteString(e.decorate(v.dec, v.head))
		case 'D':
			b.WriteString(e.decorateInner(v.dec, v.head))
		case 'n':
			b.WriteByte('\n')
		case '%':
			b.WriteByte('%')
		case 'm':
			b.WriteByte('>')
		case 'N', 'e': // notes and encoding: nothing to show
		case 'a', 'c':
			sig, tm := v.ci.Author, v.ci.AuthorTime
			if c == 'c' {
				sig, tm = v.ci.Committer, v.ci.Time
			}
			i = renderIdentity(&b, tmpl, i, c, sig, tm, date, now)
		case 'C':
			if j, ok := skipColorDirective(tmpl, i); ok {
				i = j
			} else {
				b.WriteByte('%')
				b.WriteByte('C')
			}
		case 'x':
			i = renderHexByte(&b, tmpl, i)
		case 'G':
			i = renderSignature(&b, tmpl, i)
		case 'g':
			i = renderReflog(&b, tmpl, i)
		default:
			b.WriteByte('%')
			b.WriteByte(c)
		}
	}
	return b.String()
}

// renderIdentity handles the %a?/%c? placeholders; i points at the a or c.
// It returns the index of the last byte consumed.
func renderIdentity(b *strings.Builder, tmpl string, i int, who byte, sig string, tm time.Time, date func(time.Time), now time.Time) int {
	if i+1 >= len(tmpl) {
		b.WriteByte('%')
		b.WriteByte(who)
		return i
	}
	name, email := splitSig(sig)
	switch sub := tmpl[i+1]; sub {
	case 'n', 'N':
		b.WriteString(name) // no mailmap: %aN/%aE match %an/%ae
	case 'e', 'E':
		b.WriteString(email)
	case 'l', 'L':
		b.WriteString(emailLocal(email))
	case 'd':
		date(tm)
	case 'D':
		b.WriteString(tm.Format("Mon, 2 Jan 2006 15:04:05 -0700"))
	case 'r':
		b.WriteString(relativeLogDate(tm, now))
	case 't':
		b.WriteString(strconv.FormatInt(tm.Unix(), 10))
	case 'i':
		b.WriteString(tm.Format("2006-01-02 15:04:05 -0700"))
	case 'I':
		b.WriteString(isoStrictDate(tm))
	default:
		b.WriteByte('%')
		b.WriteByte(who)
		return i
	}
	return i + 1
}

// skipColorDirective consumes a %C(...) or %C<name> color directive, following
// git's parse_color: %C(name) runs to the closing paren, and only the bare
// words red/green/blue/reset are recognized without parentheses. It returns
// the index of the last byte consumed, or ok=false for a %C git would print
// literally. Color is controlled by the shell's --color, so nothing is emitted.
func skipColorDirective(tmpl string, i int) (int, bool) {
	rest := tmpl[i+1:]
	if strings.HasPrefix(rest, "(") {
		if end := strings.IndexByte(rest, ')'); end >= 0 {
			return i + 1 + end, true
		}
		return i, false // no closing paren: git prints %C literally
	}
	for _, name := range []string{"red", "green", "blue", "reset"} {
		if strings.HasPrefix(rest, name) {
			return i + len(name), true
		}
	}
	return i, false
}

// renderHexByte expands %xNN. It returns the index of the last byte consumed.
func renderHexByte(b *strings.Builder, tmpl string, i int) int {
	if i+2 < len(tmpl) {
		if v, err := strconv.ParseUint(tmpl[i+1:i+3], 16, 8); err == nil {
			b.WriteByte(byte(v))
			return i + 2
		}
	}
	b.WriteByte('%')
	b.WriteByte('x')
	return i
}

// renderReflog handles %g*: a plain log has no reflog context, so git expands
// these to the empty string. Unknown %g sequences are copied through.
func renderReflog(b *strings.Builder, tmpl string, i int) int {
	if i+1 < len(tmpl) {
		switch tmpl[i+1] {
		case 'D', 'd', 's', 'n', 'N', 'e', 'E':
			return i + 1
		}
	}
	b.WriteByte('%')
	b.WriteByte('g')
	return i
}

// renderSignature handles %G*: commits here are never signature-verified, so
// the status is "N", the trust level is "undefined" and the signer fields are
// empty.
func renderSignature(b *strings.Builder, tmpl string, i int) int {
	if i+1 >= len(tmpl) {
		b.WriteByte('%')
		b.WriteByte('G')
		return i
	}
	switch tmpl[i+1] {
	case '?':
		b.WriteByte('N')
	case 'T':
		b.WriteString("undefined") // gpg_trust_level_to_str(TRUST_UNDEFINED)
	case 'S', 'K', 'F', 'P', 'G':
		// empty without verification
	default:
		b.WriteByte('%')
		b.WriteByte('G')
		return i
	}
	return i + 1
}
