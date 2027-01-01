package billing

import "strings"

// Currency is an ISO 4217 code in uppercase, such as "USD".
type Currency string

// currencies holds the number of minor-unit digits of each currency in ISO 4217
// list one, published 2026-09-17. Fund codes, units of account, precious metals
// and test codes are left out.
var currencies = func() map[Currency]int {
	table := map[Currency]int{}
	for digits, codes := range map[int]string{
		0: "BIF CLP DJF GNF ISK JPY KMF KRW PYG RWF UGX VND VUV XAF XOF XPF",
		2: "AED AFN ALL AMD AOA ARS AUD AWG AZN BAM BBD BDT BMD BND BOB BRL BSD BTN " +
			"BWP BYN BZD CAD CDF CHF CNY COP CRC CUP CVE CZK DKK DOP DZD EGP ERN ETB " +
			"EUR FJD FKP GBP GEL GHS GIP GMD GTQ GYD HKD HNL HTG HUF IDR ILS INR IRR " +
			"JMD KES KGS KHR KPW KYD KZT LAK LBP LKR LRD LSL MAD MDL MGA MKD MMK MNT " +
			"MOP MRU MUR MVR MWK MXN MYR MZN NAD NGN NIO NOK NPR NZD PAB PEN PGK PHP " +
			"PKR PLN QAR RON RSD RUB SAR SBD SCR SDG SEK SGD SHP SLE SOS SRD SSP STN " +
			"SVC SYP SZL THB TJS TMT TOP TRY TTD TWD TZS UAH USD UYU UZS VED VES WST " +
			"XCD XCG YER ZAR ZMW ZWG",
		3: "BHD IQD JOD KWD LYD OMR TND",
	} {
		for code := range strings.FieldsSeq(codes) {
			table[Currency(code)] = digits
		}
	}
	return table
}()

// MinorUnits returns how many digits the currency has after the decimal point. It
// returns false for a code that is not supported.
func (c Currency) MinorUnits() (int, bool) {
	digits, ok := currencies[c]
	return digits, ok
}
