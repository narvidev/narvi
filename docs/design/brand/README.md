# Narvi brand assets (v2)

The mark is a beveled arch, a doorway whose two jambs and faceted crown form a lowercase **n**, with a
four-pointed spark set inside under the keystone. It is drawn as two filled shapes on a 256-unit
grid, so it holds from a 16px favicon to a banner. The wordmark `NARVI` is outlined paths, so it
renders the same everywhere without a font installed.

<p>
  <img src="svg/logo-horizontal/narvi-logo-horizontal-dark.svg" alt="Narvi horizontal logo, dark" width="420">
  <img src="svg/logo-horizontal/narvi-logo-horizontal-light.svg" alt="Narvi horizontal logo, light" width="420">
</p>

## Colors

| Theme | Background | Arch and wordmark | Spark |
|---|---|---|---|
| Dark | `#0B0F17` | `#F8FAFC` | `#38BDF8` |
| Light | `#F8FAFC` | `#0B0F17` | `#0284C7` |

The spark is the only accent; the mono variants render the whole mark in one color.

## Files

Every mark, logo and social SVG has a PNG of the same name under `png/`; the SVG is the source.
The favicons come as their own PNG sizes.

Naming: `dark` and `light` carry their own background; `transparent-dark` is drawn for a dark
surface (light arch), `transparent-light` for a light one (dark arch).

| Path | What it is | Use for |
|---|---|---|
| `svg/mark/narvi-mark-{dark,light}.svg` | The mark on its own square ground. PNG 512×512. | App icons, avatars. |
| `svg/mark/narvi-mark-transparent-{dark,light}.svg` | The mark, no background. | Placing on an existing surface of that tone. |
| `svg/mark/narvi-mark-mono-{white,black}.svg` | The mark in a single color, no background. | One-color reproduction. |
| `svg/logo-horizontal/narvi-logo-horizontal-*.svg` | Mark + wordmark side by side, 640×200 (PNG 1280×400). | Headers, README banners, docs. |
| `svg/logo-vertical/narvi-logo-vertical-*.svg` | Mark above the wordmark, square (PNG 1024×1024). | Splash screens, square slots. |
| `svg/social/narvi-github-social-preview.svg` | Mark, wordmark and the `AUTONOMOUS CODING AGENTS` tagline on a grid, 1280×640. | GitHub repository social preview (Settings → Social preview; upload the PNG). |
| `svg/favicon/favicon.svg` | Favicon that follows the OS theme through `prefers-color-scheme`. | `<link rel="icon" type="image/svg+xml">`. |
| `svg/favicon/favicon-{dark,light}.svg` | Fixed-theme favicons on a rounded square. | Where the theme is known. |
| `png/favicon/favicon-{16x16,32x32,48x48}.png`, `favicon-light-32x32.png` | Raster favicons. | Browsers without SVG favicon support. |
| `png/favicon/apple-touch-icon.png` | 180×180. | iOS home screen. |
| `png/favicon/android-chrome-{192x192,512x512}.png` | PWA icons, referenced by `site.webmanifest`. | Android, installed web app. |
| `site.webmanifest` | Web app manifest (name, theme color `#0B0F17`, icons). | The web UI root; its icon paths are root-relative, so the two Android PNGs go next to it. |

For the GitHub organization avatar, upload `png/mark/narvi-mark-dark.png` (GitHub does not accept
SVG avatars).

## Two cuts of the arch

The favicons use a heavier, wider arch than the mark (stroke 28 units on a 168-unit outer width,
against 21.5 on 128, a 16.8% stroke ratio) and a larger spark, so the doorway still reads at 16px.
That is standard size-specific logo practice, not a second logo: use `svg/favicon/` below ~48px and
`svg/mark/` above.

The social preview's tagline is live SVG `<text>` in the system monospace stack, so the SVG renders
slightly differently per machine; the PNG is the reference for the upload.
