// Package payment manages payment settings, orders, provider selection, confirmation, fulfillment, and refunds.
//
// Entry points:
//   - runtime.go exposes the checkout, query, refund, lifecycle, and binding instances assembled by app.
//   - checkout.go validates requests, calls providers, and builds checkout responses.
//   - fulfillment.go validates notifications, confirms payment, and grants balance or subscriptions.
//
// 文件分组：
//   - configuration*.go、settings_participant.go：读取和保存支付配置，管理渠道实例。
//   - visible_*.go、method_localization.go：管理支付方式的展示来源和多语言名称。
//   - checkout*.go、recharge_coupons.go、billing_info.go：处理下单校验、充值满减报价、付款人信息和订单快照。
//   - order*.go、query_ports.go、query_types.go、document.go、statistics.go：维护订单状态，查询订单、票据和统计数据。
//   - fulfillment*.go、expiry.go：确认付款、发放权益并定时处理过期订单。
//   - refund_*.go：检查退款条件，调用渠道退款并扣回或恢复权益。
//   - provider_*.go、registry.go、load_balancer.go、instance.go：管理渠道注册、历史订单绑定和实例选择。
//   - amount_rules.go、currency.go、fee.go：计算充值金额、币种精度和手续费。
//   - resume*.go、crypto.go：签发支付恢复令牌，读取加密配置。
//   - types.go、management_ports.go：声明支付请求、渠道接口和管理存储接口。
package payment
