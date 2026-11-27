package web

// messages are the texts of the pages in one language.
type messages struct {
	Lang string

	// Shared.
	Brand, BrandHost, Continue, EmptyAddress, InvalidAddress, GoBack string

	// Pair page (/p/<code>). PairOther labels the field under a list of
	// remembered servers, PairAddress labels it when there is no list.
	PairTitle, PairLead, PairStep, PairWhich, LastUsed string
	PairOther, PairAddress, PairAddressHint            string
	HintBefore, HintStrong, HintAfter                  string
	PairFooter                                         string

	// Entry page (/go).
	EntryTitle, EntryLead, EntryUsed, EntryAddress, EntryAddressHint, EntryFooter string

	// Remember pass (/remember). The question (RememberAsk …) is shown only
	// for a server this browser does not know yet.
	RememberTitle, RememberAsk, RememberLead, RememberWarn, RememberYes, RememberNo string

	// Error pages.
	BadCodeTitle, BadCode, UnknownTitle, Unknown, LimitedTitle, Limited string
}

var nl = messages{
	Lang:           "nl",
	Brand:          "Yomi Connect",
	BrandHost:      "connect.yomi.watch",
	Continue:       "Verder",
	EmptyAddress:   "Vul het adres van je server in.",
	InvalidAddress: "Dit is geen geldig adres.",
	GoBack:         "Terug",

	PairTitle:       "Tv koppelen",
	PairLead:        "Je tv vraagt om te koppelen met code",
	PairStep:        "Kies de Yomi-server waar je tv bij hoort. Je logt daar in en bevestigt de koppeling.",
	PairWhich:       "Kies je server",
	LastUsed:        "laatst gebruikt",
	PairOther:       "Andere server",
	PairAddress:     "Adres van je server",
	PairAddressHint: "Plak de link uit je uitnodiging, of typ het adres, bijvoorbeeld abc123.s.yomi.watch:8098.",
	HintBefore:      "Al ingelogd in de Yomi-app op je beginscherm? Open de app en kies daar ",
	HintStrong:      "Apparaten › QR-code scannen",
	HintAfter:       ".",
	PairFooter:      "Yomi Connect onthoudt alleen in deze browser welke servers je gebruikt.",

	EntryTitle:       "Naar je server",
	EntryLead:        "Yomi draait op een eigen server, thuis of bij iemand die je heeft uitgenodigd. Kies waar je wilt inloggen.",
	EntryUsed:        "Eerder gebruikt op dit apparaat",
	EntryAddress:     "Adres van een server",
	EntryAddressHint: "Staat in je uitnodiging, of vraag het aan de beheerder.",
	EntryFooter:      "Yomi onthoudt alleen in deze browser welke servers je gebruikt. Je wachtwoord vul je in op je eigen server, niet hier.",

	RememberTitle: "Even geduld…",
	RememberAsk:   "Deze server onthouden?",
	RememberLead:  "Dan staat hij voortaan in je lijst als je een tv koppelt of naar je server gaat.",
	RememberWarn:  "Kies alleen Onthouden als je net zelf op deze server hebt ingelogd en het adres herkent.",
	RememberYes:   "Onthouden",
	RememberNo:    "Niet onthouden",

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
	EmptyAddress:   "Enter your server's address.",
	InvalidAddress: "That is not a valid address.",
	GoBack:         "Back",

	PairTitle:       "Pair a TV",
	PairLead:        "Your TV asks to pair with code",
	PairStep:        "Choose the Yomi server your TV belongs to. You sign in there and confirm the pairing.",
	PairWhich:       "Choose your server",
	LastUsed:        "last used",
	PairOther:       "Another server",
	PairAddress:     "Your server's address",
	PairAddressHint: "Paste the link from your invitation, or type the address, for example abc123.s.yomi.watch:8098.",
	HintBefore:      "Already signed in to the Yomi app on your home screen? Open the app and choose ",
	HintStrong:      "Devices › Scan QR code",
	HintAfter:       " there.",
	PairFooter:      "Yomi Connect only remembers, in this browser, which servers you use.",

	EntryTitle:       "Go to your server",
	EntryLead:        "Yomi runs on a server of its own, at home or with someone who invited you. Choose where you want to sign in.",
	EntryUsed:        "Used before on this device",
	EntryAddress:     "Server address",
	EntryAddressHint: "It is in your invitation, or ask the administrator.",
	EntryFooter:      "Yomi only remembers, in this browser, which servers you use. You enter your password on your own server, not here.",

	RememberTitle: "One moment…",
	RememberAsk:   "Remember this server?",
	RememberLead:  "It will then be in your list when you pair a TV or go to your server.",
	RememberWarn:  "Only choose Remember if you just signed in to this server yourself and recognize the address.",
	RememberYes:   "Remember",
	RememberNo:    "Don't remember",

	BadCodeTitle: "Unknown code",
	BadCode:      "This code is not right. Scan the QR code on your TV again.",
	UnknownTitle: "Unknown address",
	Unknown:      "Yomi Connect does not know this address.",
	LimitedTitle: "Please wait",
	Limited:      "Too many requests. Try again in a minute.",
}
