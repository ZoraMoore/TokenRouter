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
     * Whether the risk-control feature must be enabled for this route.
     * @default false
     */
    requiresRiskControl?: boolean

    /**
     * Whether the team feature must be enabled for this route.
     * @default false
     */
    requiresTeam?: boolean

    /**
     * Whether the usage-ranking feature must be enabled for this route.
     * @default false
     */
    requiresUsageRanking?: boolean

    /** User artwork galleries require administrator-enabled showcase visibility. */
    requiresPelicanShowcase?: boolean

    /**
     * Whether the creative workspace feature must be enabled for this route.
     * @default false
     */
    requiresCreative?: boolean

    /**
     * Whether the affiliate feature must be enabled for this route.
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
     * Hide AppLayout's shared title when the page provides its own title area.
     */
    hidePageHeading?: boolean

    /**
     * Hide the sidebar for full-screen workspaces such as the creative canvas, allowing content to use the available width.
     */
    hideSidebar?: boolean
  }
}
