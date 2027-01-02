package stripe

import (
	"strings"

	"github.com/gombit-dev/gombit-billing/billing"
)

// decimals says how many decimal places Stripe's amounts have in each presentment
// currency. Source: https://docs.stripe.com/currencies, read 2027-01-01. ISK and UGX
// have two at Stripe and none in ISO 4217. MGA is the other way round.
var decimals = func() map[billing.Currency]int {
	table := map[billing.Currency]int{}
	for digits, codes := range map[int]string{
		0: "BIF CLP DJF GNF JPY KMF KRW MGA PYG RWF VND VUV XAF XOF XPF",
		2: "AED AFN ALL AMD AOA ARS AUD AWG AZN BAM BBD BDT BMD BND BOB BRL BSD BWP " +
			"BYN BZD CAD CDF CHF CNY COP CRC CVE CZK DKK DOP DZD EGP ETB EUR FJD FKP " +
			"GBP GEL GIP GMD GTQ GYD HKD HNL HTG HUF IDR ILS INR ISK JMD KES KGS KHR " +
			"KYD KZT LAK LBP LKR LRD LSL MAD MDL MKD MMK MNT MOP MUR MVR MWK MXN MYR " +
			"MZN NAD NGN NIO NOK NPR NZD PAB PEN PGK PHP PKR PLN QAR RON RSD RUB SAR " +
			"SBD SCR SEK SGD SHP SLE SOS SRD SZL THB TJS TOP TRY TTD TWD TZS UAH UGX " +
			"USD UYU UZS WST XCD XCG YER ZAR ZMW",
	} {
		for code := range strings.FieldsSeq(codes) {
			table[billing.Currency(code)] = digits
		}
	}
	return table
}()

// isoAmount converts an amount from Stripe's unit to the ISO 4217 minor unit. It
// returns false if the currency's unit is not known or the amount has no exact value.
func isoAmount(currency billing.Currency, amount int64) (int64, bool) {
	from, known := decimals[currency]
	to, supported := currency.MinorUnits()
	if !known || !supported || amount < 0 || amount > billing.MaxAmountMinor {
		return 0, false
	}
	for ; from < to; from++ {
		amount *= 10
	}
	for ; from > to; from-- {
		if amount%10 != 0 {
			return 0, false
		}
		amount /= 10
	}
	return amount, true
}
