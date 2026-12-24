// The site of Argus: Starlight for the guides, plus a landing page and the live demo in src/pages.
import fs from "node:fs"
import path from "node:path"
import { defineConfig } from "astro/config"
import starlight from "@astrojs/starlight"
import { BASE, CORE, MADE, readJSON } from "./scripts/paths.mjs"

if (!fs.existsSync(path.join(MADE, "sidebar.json"))) throw new Error("Run `make site` first: it prepares the pages")

export default defineConfig({
  // The public address, for links that must be complete, such as the picture that chat programs show.
  site: process.env.SITE_URL || "http://localhost:4321",
  base: BASE,
  trailingSlash: "always",
  devToolbar: { enabled: false },
  vite: { server: { fs: { allow: [CORE] } } },
  integrations: [
    starlight({
      title: "Argus",
      logo: { src: "./src/mark.svg" },
      favicon: "/favicon.svg",
      sidebar: readJSON(path.join(MADE, "sidebar.json")),
      customCss: ["./src/styles/tokens.css", "./src/styles/guides.css"],
      components: { PageTitle: "./src/components/PageTitle.astro", SocialIcons: "./src/components/HeaderLinks.astro", Head: "./src/components/Head.astro" },
      expressiveCode: { themes: ["github-dark-default", "github-light-default"], styleOverrides: { borderRadius: "6px", frames: { shadowColor: "transparent" } } },
      disable404Route: true,
      credits: false,
    }),
  ],
})
