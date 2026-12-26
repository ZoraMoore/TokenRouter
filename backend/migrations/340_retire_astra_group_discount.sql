-- These groups used a separate discount for payers without an override.
-- Clear that discount once before all payers start using the same token card.
-- Keep the card, its unit prices, intervals and service-tier settings intact.
UPDATE pricing_config_model_pricing AS card
SET price_multiplier = NULL, updated_at = NOW()
WHERE card.billing_mode = 'token'
  AND card.reference_model = ''
  AND card.price_multiplier > 0 AND card.price_multiplier < 1
  AND lower(btrim(card.models ->> 0, E' \t\r\n\f\013')) = 'gpt-6.3-astra'
  AND card.models = jsonb_build_array(card.models ->> 0)
  AND EXISTS (
      SELECT 1 FROM pricing_config_groups AS binding
      WHERE binding.pricing_config_id = card.pricing_config_id
        AND binding.group_id IN (8, 24, 45)
  );
