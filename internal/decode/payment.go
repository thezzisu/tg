package decode

import "strings"

// transferStatus names a transfer's `<paysubtype>`. Pairing messages by
// transfer id showed 1 and 8 open a transfer, 3 follows when the receiver
// accepts it and 4 when it is returned. Other codes have no confirmed
// meaning and render as `status<n>`.
func transferStatus(code string) string {
	switch code {
	case "1", "8":
		return "sent"
	case "3":
		return "accepted"
	case "4":
		return "returned"
	}
	return "status" + code
}

// decodeTransfer renders `[transfer] <amount> <status>[ - <memo>]` from
// `<wcpayinfo>`; false without an amount, so the caller keeps the card
// display.
func decodeTransfer(content string) (string, bool) {
	info, ok := FindXMLElement(content, "wcpayinfo")
	if !ok {
		return "", false
	}
	pay := info.Body(content)
	amount, ok := cdataField(pay, "feedesc")
	if !ok {
		return "", false
	}
	// The client writes the amount with either the full-width or the Latin-1
	// currency sign; one form keeps output searchable.
	if rest, ok := strings.CutPrefix(amount, "\uffe5"); ok {
		amount = "\u00a5" + rest
	}
	out := "[transfer] " + amount
	if code, ok := cdataField(pay, "paysubtype"); ok {
		out += " " + transferStatus(code)
	}
	if memo, ok := cdataField(pay, "pay_memo"); ok {
		out += " - " + memo
	}
	return out, true
}

// decodeRedPacket renders `[red packet] <greeting>`; false without a greeting.
func decodeRedPacket(content string) (string, bool) {
	info, ok := FindXMLElement(content, "wcpayinfo")
	if !ok {
		return "", false
	}
	pay := info.Body(content)
	greeting, ok := cdataField(pay, "receivertitle")
	if !ok {
		greeting, ok = cdataField(pay, "sendertitle")
	}
	if !ok {
		return "", false
	}
	return "[red packet] " + greeting, true
}
