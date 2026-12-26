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
     * requiresRiskControl restricts the route to installations with risk
     * controls enabled.
     * @default false
     */
    requiresRiskControl?: boolean

    /**
     * requiresTeam restricts the route to installations with team management
     * enabled.
     * @default false
     */
    requiresTeam?: boolean

    /**
     * requiresUsageRanking restricts the route to installations with usage
     * rankings enabled.
     * @default false
     */
    requiresUsageRanking?: boolean

    /**
     * requiresPelicanShowcase gates the user gallery on publication by an
     * administrator.
     */
    requiresPelicanShowcase?: boolean

    /**
     * requiresCreative restricts the route to installations with the creative
     * studio enabled.
     * @default false
     */
    requiresCreative?: boolean

    /**
     * requiresAffiliate restricts the route to installations with referral
     * rebates enabled.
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
     * hidePageHeading suppresses the shared layout heading when a page
     * renders its own title area.
     */
    hidePageHeading?: boolean

    /**
     * hideSidebar gives full-screen workspaces such as the creative studio
     * the entire content width.
     */
    hideSidebar?: boolean
  }
}
