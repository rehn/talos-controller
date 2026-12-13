import type { MetadataRoute } from "next";

// Lets the app be added to the home screen, which iOS requires for push.
export const dynamic = "force-static";

export default function manifest(): MetadataRoute.Manifest {
  return {
    name: "Talos Controller",
    short_name: "Talos",
    description: "Supervise and maintain a Talos Linux cluster",
    start_url: "/",
    display: "standalone",
    background_color: "#ffffff",
    theme_color: "#3b5bdb",
    icons: [
      { src: "/icon.svg", sizes: "any", type: "image/svg+xml" },
      { src: "/apple-icon.png", sizes: "180x180", type: "image/png" },
    ],
  };
}
