package web

// messages are the texts of the pages in one language.
type messages struct {
	Lang string

	// Shared.
	Brand, BrandHost, Continue, InvalidAddress, GoBack string

	// Pair page (/k/<code>).
	PairTitle, PairLead, PairWhich, LastUsed, PairOther string
	HintBefore, HintStrong, HintAfter                   string
	PairFooter                                          string

	// Entry page (/naar-je-server).
	EntryTitle, EntryLead, EntryUsed, EntryAddress, EntryAddressHint, EntryFooter string

	// Remember pass (/onthoud).
	RememberTitle string

	// Error pages.
	BadCodeTitle, BadCode, UnknownTitle, Unknown, LimitedTitle, Limited string
}

var nl = messages{
	Lang:           "nl",
	Brand:          "Yomi Connect",
	BrandHost:      "connect.yomi.watch",
	Continue:       "Verder",
	InvalidAddress: "Dit is geen geldig adres.",
	GoBack:         "Terug",

	PairTitle:  "Tv koppelen",
	PairLead:   "Je tv vraagt om te koppelen met code",
	PairWhich:  "Naar welke server?",
	LastUsed:   "laatst gebruikt",
	PairOther:  "Of vul het adres van een andere server in",
	HintBefore: "Heb je Yomi op je beginscherm? Open Yomi en kies ",
	HintStrong: "QR-code scannen",
	HintAfter:  ".",
	PairFooter: "Yomi Connect onthoudt alleen in deze browser welke servers je gebruikt. Daarna log je in op je eigen server en kies je daar Koppelen.",

	EntryTitle:       "Naar je server",
	EntryLead:        "Yomi draait op een eigen server, thuis of bij iemand die je heeft uitgenodigd. Kies waar je wilt inloggen.",
	EntryUsed:        "Eerder gebruikt op dit apparaat",
	EntryAddress:     "Adres van een server",
	EntryAddressHint: "Staat in je uitnodiging, of vraag het aan de beheerder.",
	EntryFooter:      "Yomi onthoudt alleen in deze browser welke servers je gebruikt. Je wachtwoord vul je in op je eigen server, niet hier.",

	RememberTitle: "Even geduld…",

	BadCodeTitle: "Code onbekend",
	BadCode:      "Deze code klopt niet. Scan de QR-code op je tv opnieuw.",
	UnknownTitle: "Adres onbekend",
	Unknown:      "Dit adres kent Yomi Connect niet.",
	LimitedTitle: "Even wachten",
	Limited:      "Te veel verzoeken. Probeer het over een minuut opnieuw.",
}

var en = messages{
	Lang:           "en",
	Brand:          "Yomi Connect",
	BrandHost:      "connect.yomi.watch",
	Continue:       "Continue",
	InvalidAddress: "That is not a valid address.",
	GoBack:         "Back",

	PairTitle:  "Pair a TV",
	PairLead:   "Your TV asks to pair with code",
	PairWhich:  "Which server?",
	LastUsed:   "last used",
	PairOther:  "Or enter the address of another server",
	HintBefore: "Is Yomi on your home screen? Open Yomi and choose ",
	HintStrong: "Scan QR code",
	HintAfter:  ".",
	PairFooter: "Yomi Connect only remembers, in this browser, which servers you use. Then you sign in on your own server and choose Pair there.",

	EntryTitle:       "Go to your server",
	EntryLead:        "Yomi runs on a server of its own, at home or with someone who invited you. Choose where you want to sign in.",
	EntryUsed:        "Used before on this device",
	EntryAddress:     "Server address",
	EntryAddressHint: "It is in your invitation, or ask the administrator.",
	EntryFooter:      "Yomi only remembers, in this browser, which servers you use. You enter your password on your own server, not here.",

	RememberTitle: "One moment…",

	BadCodeTitle: "Unknown code",
	BadCode:      "This code is not right. Scan the QR code on your TV again.",
	UnknownTitle: "Unknown address",
	Unknown:      "Yomi Connect does not know this address.",
	LimitedTitle: "Please wait",
	Limited:      "Too many requests. Try again in a minute.",
}
