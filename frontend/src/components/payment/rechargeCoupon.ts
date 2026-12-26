import { formatPaymentAmount, paymentCurrencyFractionDigits } from '@/utils/payment/currency'
import type { RechargeCouponTerms } from '@/api/payment.types'

/**
 * rechargeCoupon.ts validates recharge coupon terms and formats the amounts
 * returned by the payment service. It builds integer minor units from decimal
 * text and rejects excess precision, nonpositive amounts and discounts that
 * meet or exceed the minimum purchase.
 */

export interface RechargeCouponInput {
  currency: string
  minimum: string
  discount: string
}

export function emptyRechargeCouponInput(): RechargeCouponInput {
  return { currency: 'CNY', minimum: '', discount: '' }
}

// parseRechargeCouponTerms converts decimal text to integer minor units. Excess
// precision goes back to the form for correction instead of rounding an amount.
export function parseRechargeCouponTerms(input: RechargeCouponInput): RechargeCouponTerms | null {
  const currency = input.currency.trim().toUpperCase()
  if (!/^[A-Z]{3}$/.test(currency)) return null
  const digits = paymentCurrencyFractionDigits(currency)
  const minimum = readCouponMinor(input.minimum, digits)
  const discount = readCouponMinor(input.discount, digits)
  if (minimum === null || discount === null || discount >= minimum) return null
  return { currency, minimum_minor: minimum, discount_minor: discount }
}

function readCouponMinor(value: string, digits: number): number | null {
  const parts = /^([0-9]{1,16})(?:\.([0-9]{1,3}))?$/.exec(value.trim())
  if (!parts) return null
  const fraction = parts[2] || ''
  if (fraction.length > digits) return null
  const amount = Number(parts[1] + fraction.padEnd(digits, '0'))
  return Number.isSafeInteger(amount) && amount > 0 ? amount : null
}

export function rechargeCouponAmount(minor: number, currency: string): number {
  return minor / 10 ** paymentCurrencyFractionDigits(currency)
}

export function formatRechargeCouponAmount(minor: number, currency: string): string {
  return formatPaymentAmount(rechargeCouponAmount(minor, currency), currency)
}

export function rechargeCouponLabel(terms: RechargeCouponTerms) {
  return {
    minimum: formatRechargeCouponAmount(terms.minimum_minor, terms.currency),
    discount: formatRechargeCouponAmount(terms.discount_minor, terms.currency),
    currency: terms.currency,
  }
}
