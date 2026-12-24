// The guides, as scripts/sync.mjs wrote them.
import { defineCollection } from "astro:content"
import { glob } from "astro/loaders"
import { docsSchema } from "@astrojs/starlight/schema"
import { z } from "astro/zod"

export const collections = {
  docs: defineCollection({
    loader: glob({ base: "./.argus/pages", pattern: "**/*.md" }),
    // live names the screen of the live demo that shows what a guide is about.
    schema: docsSchema({ extend: z.object({ live: z.string().optional() }) }),
  }),
}
