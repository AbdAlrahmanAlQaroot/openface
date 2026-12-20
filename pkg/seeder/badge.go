package seeder

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"strings"
)

const localBadgeCSP = "default-src 'none'; style-src 'unsafe-inline'; sandbox"

func escapeBadgeXML(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

func estimatePillTextWidth(s string) int {
	w := 0
	for _, r := range s {
		switch {
		case r == ' ' || r == 'i' || r == 'l' || r == 'I' || r == '.' || r == ':' || r == '·' || r == '/':
			w += 4
		case r == 'f' || r == 'j' || r == 'r' || r == 't' || r == '-' || r == '(' || r == ')':
			w += 5
		case r == 'm' || r == 'w' || r == 'M' || r == 'W':
			w += 9
		case r >= 'A' && r <= 'Z':
			w += 8
		default:
			w += 7
		}
	}
	return w
}

// RenderLocalImpactBadgeSVG renders a 100% locally generated, zero-JS Shields-style SVG badge
// summarizing the node's local seeding contribution. All labels clearly mark scope as "Local".
func RenderLocalImpactBadgeSVG(snap MetricsSnapshot) []byte {
	st := snap.Stats
	earned := 0
	for _, m := range snap.Milestones {
		if m.Earned {
			earned++
		}
	}
	totalMilestones := len(snap.Milestones)

	label := "OpenFace Seeder (Local)"
	var value string
	rightColor := "#16a34a" // emerald
	if st.LifetimeUploaded > 0 {
		value = fmt.Sprintf("%s delivered · %d archive%s",
			formatHumanBytes(st.LifetimeUploaded),
			snap.AdoptedCount,
			pluralS(snap.AdoptedCount),
		)
	} else if snap.AdoptedCount > 0 {
		rightColor = "#0284c7" // sky
		value = fmt.Sprintf("Seeding %d archive%s (%s)",
			snap.AdoptedCount,
			pluralS(snap.AdoptedCount),
			formatHumanBytes(snap.UsedBytes),
		)
	} else {
		rightColor = "#52525b" // zinc
		value = "Starting up"
	}
	if totalMilestones > 0 && earned > 0 {
		value += fmt.Sprintf(" · %d/%d milestones", earned, totalMilestones)
	}

	leftW := estimatePillTextWidth(label) + 18
	rightW := estimatePillTextWidth(value) + 18
	totalW := leftW + rightW
	leftCenter := leftW * 5
	rightCenter := (leftW + rightW/2) * 10
	leftTextLen := (leftW - 12) * 10
	rightTextLen := (rightW - 12) * 10

	escLabel := escapeBadgeXML(label)
	escValue := escapeBadgeXML(value)
	title := escapeBadgeXML(label + ": " + value)

	return []byte(fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="22" role="img" aria-label="%s"><title>%s</title><linearGradient id="s" x2="0" y2="100%%"><stop offset="0" stop-color="#bbb" stop-opacity=".1"/><stop offset="1" stop-opacity=".1"/></linearGradient><clipPath id="r"><rect width="%d" height="22" rx="4" fill="#fff"/></clipPath><g clip-path="url(#r)"><rect width="%d" height="22" fill="#27272a"/><rect x="%d" width="%d" height="22" fill="%s"/><rect width="%d" height="22" fill="url(#s)"/></g><g fill="#fff" text-anchor="middle" font-family="Verdana,Geneva,DejaVu Sans,sans-serif" text-rendering="geometricPrecision" font-size="110"><text aria-hidden="true" x="%d" y="158" fill="#010101" fill-opacity=".3" transform="scale(.1)" textLength="%d">%s</text><text x="%d" y="148" transform="scale(.1)" fill="#fff" textLength="%d">%s</text><text aria-hidden="true" x="%d" y="158" fill="#010101" fill-opacity=".3" transform="scale(.1)" textLength="%d">%s</text><text x="%d" y="148" transform="scale(.1)" fill="#fff" textLength="%d">%s</text></g></svg>`,
		totalW, title, title,
		totalW,
		leftW, leftW, rightW, rightColor, totalW,
		leftCenter, leftTextLen, escLabel,
		leftCenter, leftTextLen, escLabel,
		rightCenter, rightTextLen, escValue,
		rightCenter, rightTextLen, escValue,
	))
}

// RenderLocalImpactCardSVG renders a compact, self-contained 520x164 SVG contributor card
// suitable for sharing local seeding milestones in GitHub profiles or community posts.
func RenderLocalImpactCardSVG(snap MetricsSnapshot) []byte {
	st := snap.Stats
	earned := 0
	for _, m := range snap.Milestones {
		if m.Earned {
			earned++
		}
	}
	totalMilestones := len(snap.Milestones)

	peerShort := strings.TrimSpace(snap.PeerID)
	if len(peerShort) > 20 {
		peerShort = peerShort[:20] + "…"
	}
	if peerShort == "" {
		peerShort = "local-node"
	}

	lifetime := escapeBadgeXML(formatHumanBytes(st.LifetimeUploaded))
	last30d := escapeBadgeXML(formatHumanBytes(st.Last30DaysUploaded))
	committed := escapeBadgeXML(formatHumanBytes(snap.UsedBytes))
	archivesLabel := escapeBadgeXML(fmt.Sprintf("%d archive%s · %d/%d", snap.AdoptedCount, pluralS(snap.AdoptedCount), earned, totalMilestones))
	footerLeft := escapeBadgeXML(fmt.Sprintf("openface.co · %s", peerShort))
	region := strings.TrimSpace(snap.Region)
	if region == "" {
		region = "global"
	}
	footerRight := escapeBadgeXML(fmt.Sprintf("%d active day%s · %s", st.ActiveDays, pluralS(st.ActiveDays), region))

	return []byte(fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="520" height="164" viewBox="0 0 520 164" role="img" aria-label="OpenFace Local Seeder Impact Card"><title>OpenFace Local Seeder Impact Card</title><rect width="520" height="164" rx="12" fill="#09090b"/><rect x="0.5" y="0.5" width="519" height="163" rx="11.5" fill="none" stroke="#27272a"/><circle cx="26" cy="28" r="5" fill="#22c55e"/><text x="38" y="33" fill="#f4f4f5" font-family="-apple-system,BlinkMacSystemFont,Segoe UI,Roboto,sans-serif" font-size="14" font-weight="700">OpenFace Local Seeder</text><rect x="422" y="16" width="78" height="22" rx="11" fill="#14532d" fill-opacity="0.45" stroke="#22c55e" stroke-opacity="0.45"/><text x="461" y="31" text-anchor="middle" fill="#86efac" font-family="ui-monospace,SFMono-Regular,Menlo,monospace" font-size="10.5" font-weight="600">100%% Local</text><rect x="20" y="50" width="152" height="68" rx="8" fill="#16161a" stroke="#27272a"/><text x="32" y="70" fill="#a1a1aa" font-family="-apple-system,BlinkMacSystemFont,Segoe UI,Roboto,sans-serif" font-size="10.5">Lifetime Delivered</text><text x="32" y="96" fill="#22c55e" font-family="ui-monospace,SFMono-Regular,Menlo,monospace" font-size="18" font-weight="700">%s</text><rect x="184" y="50" width="152" height="68" rx="8" fill="#16161a" stroke="#27272a"/><text x="196" y="70" fill="#a1a1aa" font-family="-apple-system,BlinkMacSystemFont,Segoe UI,Roboto,sans-serif" font-size="10.5">Last 30 Days</text><text x="196" y="96" fill="#f4f4f5" font-family="ui-monospace,SFMono-Regular,Menlo,monospace" font-size="18" font-weight="700">%s</text><rect x="348" y="50" width="152" height="68" rx="8" fill="#16161a" stroke="#27272a"/><text x="360" y="70" fill="#a1a1aa" font-family="-apple-system,BlinkMacSystemFont,Segoe UI,Roboto,sans-serif" font-size="10.5">Committed · Badges</text><text x="360" y="91" fill="#f4f4f5" font-family="ui-monospace,SFMono-Regular,Menlo,monospace" font-size="15" font-weight="700">%s</text><text x="360" y="108" fill="#a1a1aa" font-family="ui-monospace,SFMono-Regular,Menlo,monospace" font-size="10">%s</text><line x1="20" y1="132" x2="500" y2="132" stroke="#27272a"/><text x="20" y="150" fill="#94949f" font-family="ui-monospace,SFMono-Regular,Menlo,monospace" font-size="10.5">%s</text><text x="500" y="150" text-anchor="end" fill="#94949f" font-family="ui-monospace,SFMono-Regular,Menlo,monospace" font-size="10.5">%s</text></svg>`,
		lifetime, last30d, committed, archivesLabel, footerLeft, footerRight,
	))
}
