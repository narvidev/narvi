// The four people the demo can sign in as, one per role, so the persona
// switcher shows each role's screens. Invented people of the fictional
// `acme` organisation the mockups use; every address is under the reserved
// .example domain.
import type { Member } from '@narvi/contracts/rest-dtos'

export type DemoRole = Member['role']

export const DEMO_ROLES: readonly DemoRole[] = ['admin', 'maintainer', 'member', 'viewer']

const JOINED = '2026-03-02T09:00:00Z'

function person(id: string, identityId: string, displayName: string, login: string, role: DemoRole): Member {
  return {
    id,
    email: `${login}@acme.example`,
    displayName,
    role,
    disabled: false,
    createdAt: JOINED,
    identities: [{ id: identityId, provider: 'github', externalId: login, linkedVia: 'auto_email', createdAt: JOINED }],
  }
}

export const PERSONAS: Record<DemoRole, Member> = {
  admin: person('a3f1c2d4-1b2c-4d3e-8f40-5a6b7c8d9e01', '1d0a0001-0000-4000-8000-00000000a001', 'Maya Okafor', 'maya-okafor', 'admin'),
  maintainer: person('b4e2d3c5-2c3d-4e4f-9a51-6b7c8d9e0f02', '1d0a0002-0000-4000-8000-00000000a002', 'Tomás Reyes', 'tomas-reyes', 'maintainer'),
  member: person('c5f3e4d6-3d4e-4f5a-8b62-7c8d9e0f1a03', '1d0a0003-0000-4000-8000-00000000a003', 'Priya Nair', 'priya-nair', 'member'),
  viewer: person('d6a4f5e7-4e5f-4a6b-9c73-8d9e0f1a2b04', '1d0a0004-0000-4000-8000-00000000a004', 'Jonas Berg', 'jonas-berg', 'viewer'),
}

/** The localStorage key holding the chosen persona. Everything else the demo holds lives in memory and resets on reload. */
export const PERSONA_STORAGE_KEY = 'narvi-demo:persona'

function isDemoRole(value: unknown): value is DemoRole {
  return typeof value === 'string' && (DEMO_ROLES as readonly string[]).includes(value)
}

/** readPersonaChoice returns the stored persona, admin when none is stored or storage is unavailable. */
export function readPersonaChoice(storage: Pick<Storage, 'getItem'> | undefined): DemoRole {
  try {
    const stored = storage?.getItem(PERSONA_STORAGE_KEY)
    return isDemoRole(stored) ? stored : 'admin'
  } catch {
    return 'admin'
  }
}

export function writePersonaChoice(storage: Pick<Storage, 'setItem'> | undefined, role: DemoRole): void {
  try {
    storage?.setItem(PERSONA_STORAGE_KEY, role)
  } catch {
    // Storage unavailable: the choice lasts until the reload only.
  }
}
