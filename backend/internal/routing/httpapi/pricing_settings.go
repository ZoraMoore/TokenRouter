package httpapi

import (
	"encoding/json"

	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// pricing_settings.go decodes optional billing prices and constructs partial
// billing-settings updates.
// Operation price updates need three meanings: omit a field to retain its
// override, send null to clear it, or send zero to make the operation free. A
// numeric pointer alone merges omission and null, so optionalBillingPrice
// records presence separately while the JSON decoder keeps the optional
// amount.
//
// billingSettingsRequest passes this presence and the remaining optional
// settings into BillingSettingsPatch. Creation applies the patch to default
// settings and updates apply it to stored settings; the patch consumer
// validates the resulting values. Ordinary pointer settings retain omissions,
// and operation-price updates can still distinguish a clearing request from
// an unchanged value.

// optionalBillingPrice retains JSON field presence alongside a nullable
// operation amount.
type optionalBillingPrice struct {
	routing.PriceUpdate // supplied presence and amount
}

// billingSettingsRequest decodes optional shared billing policies and
// operation-price overrides.
type billingSettingsRequest struct {
	ImageRateIndependent         *bool                `json:"image_rate_independent"`
	ImageRateMultiplier          *float64             `json:"image_rate_multiplier"`
	PeakRateEnabled              *bool                `json:"peak_rate_enabled"`
	PeakStart                    *string              `json:"peak_start"`
	PeakEnd                      *string              `json:"peak_end"`
	PeakRateMultiplier           *float64             `json:"peak_rate_multiplier"`
	LongContextPricingEnabled    *bool                `json:"long_context_pricing_enabled"`
	FreeOpenAIFast               *bool                `json:"free_openai_fast"`
	BatchImageDiscountMultiplier *float64             `json:"batch_image_discount_multiplier"`
	BatchImageHoldMultiplier     *float64             `json:"batch_image_hold_multiplier"`
	WebSearchPricePerCall        optionalBillingPrice `json:"web_search_price_per_call"`
	SearchPricePer1k             optionalBillingPrice `json:"search_price_per_1k"`
	AudioRealtimePricePerMin     optionalBillingPrice `json:"audio_realtime_price_per_min"`
	AudioTTSPricePerMillionChars optionalBillingPrice `json:"audio_tts_price_per_million_chars"`
	AudioSTTPricePerHour         optionalBillingPrice `json:"audio_stt_price_per_hour"`
}

// UnmarshalJSON records that an operation price was supplied and decodes its
// optional numeric value. JSON null leaves Value nil, zero creates a nonnil
// zero, and omission bypasses this method so a fresh request retains
// Set=false.
//
// Set becomes true before decoding, including when JSON decoding returns an
// error; handlers discard such invalid requests. The presence flag lets
// BillingSettingsPatch.Apply clear overrides without confusing that action
// with leaving stored settings unchanged.
func (p *optionalBillingPrice) UnmarshalJSON(data []byte) error {
	p.Set = true
	return json.Unmarshal(data, &p.Value)
}

// patch returns the supplied billing settings for application by
// BillingSettingsPatch.Apply. It retains decoded pointers and operation-price
// presence, so the consumer can distinguish an unchanged value from a cleared
// or zero override.
func (r billingSettingsRequest) patch() routing.BillingSettingsPatch {
	return routing.BillingSettingsPatch{
		ImageRateIndependent:         r.ImageRateIndependent,
		ImageRateMultiplier:          r.ImageRateMultiplier,
		PeakRateEnabled:              r.PeakRateEnabled,
		PeakStart:                    r.PeakStart,
		PeakEnd:                      r.PeakEnd,
		PeakRateMultiplier:           r.PeakRateMultiplier,
		LongContextPricingEnabled:    r.LongContextPricingEnabled,
		FreeOpenAIFast:               r.FreeOpenAIFast,
		BatchImageDiscountMultiplier: r.BatchImageDiscountMultiplier,
		BatchImageHoldMultiplier:     r.BatchImageHoldMultiplier,
		WebSearchPricePerCall:        r.WebSearchPricePerCall.PriceUpdate,
		SearchPricePer1k:             r.SearchPricePer1k.PriceUpdate,
		AudioRealtimePricePerMin:     r.AudioRealtimePricePerMin.PriceUpdate,
		AudioTTSPricePerMillionChars: r.AudioTTSPricePerMillionChars.PriceUpdate,
		AudioSTTPricePerHour:         r.AudioSTTPricePerHour.PriceUpdate,
	}
}
