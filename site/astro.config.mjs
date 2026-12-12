import { defineConfig } from "astro/config";
import starlight from "@astrojs/starlight";

export default defineConfig({
  base: "/fartex/",
  integrations: [
    starlight({
      title: "fartex",
      description: "Open-source, defensive AI agents for incident response.",
      pagefind: false,
    }),
  ],
});
