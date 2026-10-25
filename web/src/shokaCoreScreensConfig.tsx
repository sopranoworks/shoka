import { type CoreScreensConfig, type SettingsItem } from '@shoka/web-core'
import { LibrarianStatusPage } from './pages/LibrarianStatusPage'

// Shoka's own extensions to the reusable core-screens framework.
//
// The Librarian status page (ask_the_librarian status and the health of its embedding and ranking roles, B-73) is a
// Shoka-specific feature, so — exactly like GitCote injects its own Settings
// items via `extraSettingsItems` — Shoka adds it through the generic `extras`
// seam rather than baking it into @shoka/web-core's built-in registry. This keeps
// web-core product-neutral: it has zero knowledge of the Librarian. Shoka is now a
// consumer of its own generic settings framework, just like GitCote and Rohrpost.
//
// The item is appended after the built-ins (matching its previous position at the
// end of the Settings list) and is super-user-only, identical to before the move.
const extraSettingsItems: SettingsItem[] = [
  {
    id: 'librarian',
    label: 'Librarian',
    visible: (v) => v.isSuperUser,
    component: LibrarianStatusPage,
    deniedBody: 'You do not have permission to view the librarian status.',
  },
]

export const shokaCoreScreensConfig: CoreScreensConfig = {
  extraSettingsItems,
}
