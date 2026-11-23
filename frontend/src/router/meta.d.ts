import 'vue-router'

// meta.d.ts declares route metadata consumed by navigation guards and shared layouts.
// Authentication defaults to required when its flag is omitted, while feature and
// administrator flags opt into additional checks; title and layout fields control the
// surrounding page presentation.

declare module 'vue-router' {
  // RouteMeta extends Vue Router records with application access, title, and layout
  // rules.
  interface RouteMeta {
    // requiresAuth defaults to protected access when omitted; only an explicit false
    // value permits the public-route branch.
    requiresAuth?: boolean // Authentication requirement, defaulting to true.

    // requiresAdmin adds an administrator-role check when true, redirecting
    // authenticated non-administrators to the user dashboard before feature checks.
    requiresAdmin?: boolean // Administrator role requirement flag.

    title?: string // Literal page title text.

    // breadcrumbs supplies optional navigation labels and destinations to breadcrumb
    // consumers; each omitted destination leaves its item as a display label.
    breadcrumbs?: Array<{
      label: string // Visible breadcrumb label text.
      to?: string // Optional breadcrumb navigation destination.
    }>

    /**
     * Icon name for this route (for sidebar navigation)
     */
    icon?: string

    /**
     * Whether to hide this route from navigation menu
     * @default false
     */
    hideInMenu?: boolean

    /**
     * Whether this route requires internal payment system to be enabled
     * @default false
     */
    requiresPayment?: boolean

    /**
     * 是否要求风控中心功能开关已启用
     * @default false
     */
    requiresRiskControl?: boolean

    /**
     * 是否要求团队功能开关已启用
     * @default false
     */
    requiresTeam?: boolean

    /**
     * 是否要求用量排行功能开关已启用
     * @default false
     */
    requiresUsageRanking?: boolean

    /** 用户作品画廊要求管理员开放展示。 */
    requiresPelicanShowcase?: boolean

    /**
     * 是否要求创作台功能开关已启用
     * @default false
     */
    requiresCreative?: boolean

    /**
     * 是否要求邀请返利功能开关已启用
     * @default false
     */
    requiresAffiliate?: boolean

    /**
     * i18n key for the page title
     */
    titleKey?: string

    /**
     * i18n key for the page description
     */
    descriptionKey?: string

    /**
     * 页面自身已经提供标题区时，隐藏 AppLayout 的通用标题。
     */
    hidePageHeading?: boolean

    /**
     * 全屏工作区页面（如创作台）隐藏侧栏，内容区占满可用宽度。
     */
    hideSidebar?: boolean
  }
}
