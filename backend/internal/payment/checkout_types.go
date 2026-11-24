package payment

import (
	"time"

	"github.com/TokenFlux/TokenRouter/internal/billing"
)

// checkout_types.go defines purchase inputs and the order or OAuth
// continuation returned to checkout clients.
// Checkout can return either a newly created local order or a WeChat
// OAuth step required before creating it. Monetary fields describe the
// base or credited entitlement and the separate channel amount, while
// provider-specific payloads carry the next action expected by the
// checkout frontend.

// CreateOrderRequest supplies buyer, product, channel, and client context for checkout.
type CreateOrderRequest struct {
	UserID          int64
	Amount          float64
	PaymentType     string
	OpenID          string
	ClientIP        string
	IsMobile        bool
	IsWeChatBrowser bool
	SrcHost         string
	SrcURL          string
	ReturnURL       string
	PaymentSource   string
	OrderType       string
	PlanID          int64
	CouponID        int64
	BillingInfo     *BillingInfo
	Locale          string

	couponSnapshot *billing.RechargeCouponSnapshot
}

// CreateOrderResponse returns checkout amounts and the provider-specific next action.
// ResultType selects that action; an OAuth-required response precedes
// order creation and leaves OrderID and stored-order status unset.
type CreateOrderResponse struct {
	OrderID int64 `json:"order_id"` // created local order identifier
	// AmountCurrency identifies a persisted subscription's face amount. Balance
	// quantities and pre-creation authorization responses leave this field absent.
	AmountCurrency string `json:"amount_currency,omitempty"`
	// Amount is the created order's entitlement amount in the ordinary
	// response. The pre-creation WeChat OAuth response instead returns
	// the checkout base supplied to that authorization step.
	Amount         float64                         `json:"amount"`          // returned entitlement or base
	PayAmount      float64                         `json:"pay_amount"`      // channel amount including fees
	FeeRate        float64                         `json:"fee_rate"`        // supplied fee percentage
	FeeFixed       float64                         `json:"fee_fixed"`       // calculated fixed fee
	FeeRateAmount  float64                         `json:"fee_rate_amount"` // calculated percentage fee
	FeeAmount      float64                         `json:"fee_amount"`      // combined channel fees
	CouponSnapshot *billing.RechargeCouponSnapshot `json:"coupon_snapshot,omitempty"`
	Status         string                          `json:"status"`                   // returned local order state
	ResultType     CreatePaymentResultType         `json:"result_type,omitempty"`    // checkout next-action variant
	PaymentType    string                          `json:"payment_type"`             // selected payment method
	OutTradeNo     string                          `json:"out_trade_no,omitempty"`   // merchant order number
	PayURL         string                          `json:"pay_url,omitempty"`        // hosted checkout URL
	QRCode         string                          `json:"qr_code,omitempty"`        // payment QR payload
	ClientSecret   string                          `json:"client_secret,omitempty"`  // provider client-side secret
	CustomerID     string                          `json:"customer_id,omitempty"`    // provider customer identifier
	InvoiceID      string                          `json:"invoice_id,omitempty"`     // provider invoice identifier
	InvoiceURL     string                          `json:"invoice_url,omitempty"`    // hosted invoice URL
	InvoicePDF     string                          `json:"invoice_pdf,omitempty"`    // invoice PDF URL
	InvoiceStatus  string                          `json:"invoice_status,omitempty"` // recorded invoice state
	IntentID       string                          `json:"intent_id,omitempty"`      // provider payment intent
	Currency       string                          `json:"currency,omitempty"`       // provider payment currency
	CountryCode    string                          `json:"country_code,omitempty"`   // provider checkout region
	PaymentEnv     string                          `json:"payment_env,omitempty"`    // provider frontend environment
	OAuth          *WechatOAuthInfo                `json:"oauth,omitempty"`          // WeChat authorization next step
	// JSAPI and JSAPIPayload are compatible response names assigned the
	// same provider JSAPI pointer by BuildCreateOrderResponse. Callers
	// treat their payload as shared when accessing either field.
	JSAPI        *WechatJSAPIPayload `json:"jsapi,omitempty"`         // WeChat invocation payload
	JSAPIPayload *WechatJSAPIPayload `json:"jsapi_payload,omitempty"` // compatible WeChat invocation payload
	ExpiresAt    time.Time           `json:"expires_at"`              // created order deadline
	PaymentMode  string              `json:"payment_mode,omitempty"`  // selected channel mode
	// ResumeToken is populated when checkout can sign a resume token for
	// a nonempty canonical return page. It binds the local order and
	// selected channel to the continuation flow.
	ResumeToken string `json:"resume_token,omitempty"` // signed order-resume token
	// AlipayMobilePrecreateDeepLink signals that the selected mobile
	// Alipay precreate flow returned a nonblank QR code. Checkout fills
	// it after building the ordinary created-order response.
	AlipayMobilePrecreateDeepLink bool `json:"alipay_mobile_precreate_deep_link,omitempty"` // Alipay mobile-link availability
}
