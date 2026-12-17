# Narvi brand assets (final)

This is the final logo kit, version `final-exact-v3` (see [`TOKENS.json`](TOKENS.json), which records
its geometry and colors). It replaces the v2 kit.

The mark is a sculpted pointed arch: two concentric bevels, outer and inner, rise from chamfered feet to
a pointed crown, and a four-pointed spark with a pale core stands inside it, with no glow. Each face of
the arch is its own gradient, defined in the SVG's own coordinates, so the light falls the same way at
any size. The wordmark `NARVI` is outlined paths, so it renders the same everywhere without a font
installed.

<p>
  <img src="svg/logo-horizontal/narvi-logo-horizontal-dark.svg" alt="Narvi horizontal logo, dark" width="420">
  <img src="svg/logo-horizontal/narvi-logo-horizontal-light.svg" alt="Narvi horizontal logo, light" width="420">
</p>

## Colors

| | Dark theme | Light theme |
|---|---|---|
| Background | `#0C0F16` | `#F8FAFC` |
| Outer bevel | `#FFFFFF` → `#F1F5F9` → `#B8C9D7` | `#334155` → `#0F172A` |
| Inner bevel | `#5B738A` → `#A8BCCB` | `#64748B` → `#475569` |
| Spark | `#3EC4F8`, core `#E0F2FE` | `#0EA5E9`, core `#BAE6FD` |
| Wordmark | `#F8FAFC` | `#0B0F17` |

The spark is the only accent; the mono variants render the whole mark in one color, each face at its
own opacity.

The mockups take every color of their palette from these (decision 65 in
[`../mockups.html`](../mockups.html), which amends 42 and 61). The dark page is the background,
`#0C0F16`; the light page is a pale steel at the light inner bevel's hue, `#E0E5ED`, not white; ink,
secondary text and lines come from the bevels. The accent is the spark: `#3EC4F8` dark, and `#006D9D`
light, the spark darkened at its own hue until text holds 4.5:1 on the light page, since white on
`#0EA5E9` is 2.8:1. `--spark`, the live mark, never carries text: `#3EC4F8` dark and `#008BC7` light,
darkened the same way to 3:1, since `#0EA5E9` gives 2.19:1 on that page; the logo keeps its own spark.
The web UI's `tokens.css` holds the same values, and a web test compares its theme blocks with the
mockups' so the two cannot drift apart.

## Files

Every mark, logo and social SVG has a PNG of the same name under `png/`; the SVG is the source.
The favicons come as their own PNG sizes.

Naming: `dark` and `light` carry their own background; `transparent-dark` is drawn for a dark
surface (light arch), `transparent-light` for a light one (dark arch).

| Path | What it is | Use for |
|---|---|---|
| `svg/mark/narvi-mark-{dark,light}.svg` | The mark on its own square ground, 256×256 (PNG 512×512). | App icons, avatars. |
| `svg/mark/narvi-mark-transparent-{dark,light}.svg` | The mark, no background. | Placing on an existing surface of that tone. |
| `svg/mark/narvi-mark-mono-{white,black}.svg` | The mark in a single color, no background. | One-color reproduction. |
| `svg/logo-horizontal/narvi-logo-horizontal-*.svg` | Mark + wordmark side by side, 640×200 (PNG 1280×400). | Headers, README banners, docs. The web UI's `NarviLogo` draws the two `transparent` ones. |
| `svg/logo-vertical/narvi-logo-vertical-*.svg` | Mark above the wordmark, 512×512 (PNG 1024×1024). | Splash screens, square slots. |
| `svg/social/narvi-github-social-preview.svg` | Mark, wordmark and the `AUTONOMOUS CODING AGENTS` tagline on a grid, 1280×640. | GitHub repository social preview (Settings → Social preview; upload the PNG). |
| `svg/favicon/favicon.svg` | Favicon that follows the OS theme through `prefers-color-scheme`. | `<link rel="icon" type="image/svg+xml">`. |
| `svg/favicon/favicon-{dark,light}.svg` | Fixed-theme favicons on a rounded square. | Where the theme is known. |
| `png/favicon/favicon-{16x16,32x32,48x48}.png`, `favicon-light-32x32.png` | Raster favicons. | Browsers without SVG favicon support. |
| `png/favicon/apple-touch-icon.png` | 180×180. | iOS home screen. |
| `png/favicon/android-chrome-{192x192,512x512}.png` | PWA icons, referenced by `site.webmanifest`. | Android, installed web app. |
| `site.webmanifest` | Web app manifest (name, theme and background color `#0C0F16`, icons). | The web UI root; its icon paths are root-relative, so the two Android PNGs go next to it. |
| `TOKENS.json` | The kit's version, concept, geometry and colors. | Checking a color or a measure against the source. |

The web UI ships the favicon set and the manifest from `web/public/`, byte-for-byte copies of the files
above; `web/src/components/brand/__tests__/publicAssets.test.ts` fails when a copy drifts.

For the GitHub organization avatar, upload `png/mark/narvi-mark-dark.png` (GitHub does not accept
SVG avatars).

## One cut at every size

The favicons draw the same arch as the mark, scaled up by about 6% so it fills more of the tile; the
v2 kit's heavier favicon cut is gone. Every SVG here draws at any size; the PNGs are fixed renders.

## Inlining an SVG

Each file prefixes its gradient ids with its own name (`hlogo-tdark-`, `mark-light-`, …), so two
different files can sit inline on one page. The same file inlined twice cannot: both copies would
declare the same ids, and every `url(#…)` would resolve to the first, which may be hidden. The web UI's
`NarviLogo` gives each instance its own ids for that reason, and the mockups define the logo's
gradients once for the whole page.

The social preview's tagline is live SVG `<text>` in the system monospace stack, so the SVG renders
slightly differently per machine; the PNG is the reference for the upload.
