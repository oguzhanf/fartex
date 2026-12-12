import { defineConfig } from "astro/config";
import starlight from "@astrojs/starlight";

export default defineConfig({
  base: "/fartex/",
  integrations: [
    starlight({
      title: "fartex",
      description: "Open-source incident response, run on your own machine.",
      sidebar: [
        { label: "Quick start", slug: "quick-start" },
        { label: "How it works", slug: "how-it-works" },
        { label: "Status", slug: "status" },
      ],
    }),
  ],
});
