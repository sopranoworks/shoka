import { createContext, useContext, type ReactNode } from 'react'

// The client-side administrator predicate for the OAuth management surface.
// It gates whether the management
// view and its palette entry are EXPOSED — but this is the SECONDARY gate: the
// authoritative one is server-side (manager.go's AdminAuthorizer on
// OAUTH_LIST/OAUTH_REVOKE). Hiding the UI alone is not security; the server
// refuses a non-admin regardless.
//
// ATTACH POINT: the single-user operator IS the administrator, so this
// defaults to true — the operator sees and uses the screen normally. A real
// authenticated identity drives this value (and the matching server seam)
// through the `value` prop, and non-admins then do not see the entry. The prop
// is the injection point (and lets tests drive the non-admin path).

const Ctx = createContext<boolean>(true)

export function AdminProvider({
  value = true,
  children,
}: {
  value?: boolean
  children: ReactNode
}) {
  return <Ctx.Provider value={value}>{children}</Ctx.Provider>
}

export function useIsAdmin(): boolean {
  return useContext(Ctx)
}
