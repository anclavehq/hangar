import { defineConfig } from "astro/config";
import starlight from "@astrojs/starlight";
import mdx from "@astrojs/mdx";
import tailwindcss from "@tailwindcss/vite";

const movedPages = {
  "/introduction/": "/docs/start/introduction/",
  "/getting-started/": "/docs/start/quickstart/",
  "/guides/self-hosting/": "/docs/deploy/docker/",
  "/configuration/": "/docs/configure/configuration/",
  "/sse/": "/docs/s3/encryption/",
  "/guides/spa-hosting/": "/docs/s3/spa-hosting/",
  "/operations/sse-key-rotation/": "/docs/operate/key-rotation/",
  "/observability/metrics/": "/docs/operate/metrics/",
  "/cluster/": "/docs/cluster/overview/",
  "/api/http/": "/docs/reference/http-api/",
  "/api/s3/": "/docs/reference/s3-api/",
  "/s3-compatibility/": "/docs/reference/s3-compatibility/",
  "/architecture/": "/docs/start/introduction/",
  "/operations/versioning/": "/docs/s3/versioning/",
  "/operations/object-lock/": "/docs/s3/object-lock/",
  "/operations/lifecycle/": "/docs/s3/lifecycle/",
  "/operations/cors/": "/docs/s3/cors/",
  "/operations/tagging/": "/docs/s3/tagging/",
  "/operations/conditional-requests/": "/docs/s3/conditional-requests/",
  "/operations/post-policy/": "/docs/s3/post-policy/",
  "/operations/multipart-copy/": "/docs/s3/multipart-copy/",
  "/operations/virtual-host/": "/docs/s3/virtual-host/",
  "/operations/website/": "/docs/s3/website/",
  "/operations/bucket-logging/": "/docs/s3/bucket-logging/",
  "/operations/bucket-encryption/": "/docs/s3/bucket-encryption/",
  "/operations/backup-restore/": "/docs/operate/backup-restore/",
  "/operations/scrub/": "/docs/operate/scrub/",
  "/operations/disk-safeguards/": "/docs/operate/disk-safeguards/",
  "/operations/audit/": "/docs/operate/audit/",
};

const page = (label, slug) => ({ label, slug: `docs/${slug}` });

export default defineConfig({
  site: "https://hangar.mth.lc",
  compressHTML: true,
  redirects: {
    "/docs/": "/docs/start/introduction/",
    ...movedPages,
  },
  integrations: [
    starlight({
      title: "Hangar",
      description:
        "S3-compatible object storage in a single Go binary, with inline deduplication.",
      logo: {
        light: "./src/assets/logo-light.svg",
        dark: "./src/assets/logo-dark.svg",
      },
      favicon: "/favicon.svg",
      social: [
        { icon: "github", label: "GitHub", href: "https://github.com/anclavehq/hangar" },
      ],
      editLink: {
        baseUrl: "https://github.com/anclavehq/hangar/edit/main/website/",
      },
      lastUpdated: true,
      pagination: true,
      credits: false,
      customCss: ["./src/styles/starlight.css"],
      components: {
        ThemeProvider: "./src/components/ThemeProvider.astro",
        ThemeSelect: "./src/components/ThemeSelect.astro",
      },
      expressiveCode: {
        themes: ["github-dark", "github-light"],
        useStarlightUiThemeColors: true,
        styleOverrides: {
          borderRadius: "0",
          borderColor: "var(--color-line)",
          codeFontFamily: "var(--font-mono)",
          uiFontFamily: "var(--font-mono)",
          codeBackground: "var(--color-surface)",
          frames: {
            shadowColor: "transparent",
            editorTabBarBackground: "var(--color-surface-2)",
            terminalTitlebarBackground: "var(--color-surface-2)",
          },
        },
      },
      head: [
        { tag: "meta", attrs: { name: "theme-color", content: "#141414" } },
      ],
      sidebar: [
        {
          label: "Start",
          items: [
            page("Introduction", "start/introduction"),
            page("Quickstart", "start/quickstart"),
          ],
        },
        {
          label: "Deploy",
          items: [
            page("Docker", "deploy/docker"),
            page("Reverse proxy and TLS", "deploy/tls"),
            page("FIPS 140 mode", "deploy/fips"),
            page("Verify a release", "deploy/verify"),
            page("Upgrading to 0.17", "deploy/upgrade-0-17"),
            page("Upgrading to 0.16", "deploy/upgrade"),
          ],
        },
        {
          label: "Configure",
          items: [
            page("Configuration file", "configure/configuration"),
            page("Admin token and S3 keys", "configure/access"),
          ],
        },
        {
          label: "S3 features",
          items: [
            page("Versioning", "s3/versioning"),
            page("Object Lock", "s3/object-lock"),
            page("Bucket policies", "s3/bucket-policies"),
            page("Lifecycle", "s3/lifecycle"),
            page("Encryption", "s3/encryption"),
            page("Bucket default encryption", "s3/bucket-encryption"),
            page("Tagging", "s3/tagging"),
            page("CORS", "s3/cors"),
            page("Conditional requests", "s3/conditional-requests"),
            page("Browser POST uploads", "s3/post-policy"),
            page("Multipart copy", "s3/multipart-copy"),
            page("Virtual-host addressing", "s3/virtual-host"),
            page("Static website hosting", "s3/website"),
            page("Host a single-page app", "s3/spa-hosting"),
            page("Bucket access logging", "s3/bucket-logging"),
            page("Event notifications", "s3/event-notifications"),
          page("Bucket replication", "s3/replication"),
          ],
        },
        {
          label: "Operate",
          items: [
            page("Multiple drives and erasure coding", "operate/drives"),
            page("Backup and restore", "operate/backup-restore"),
            page("Integrity scrub", "operate/scrub"),
            page("Disk safeguards", "operate/disk-safeguards"),
            page("Encryption key rotation", "operate/key-rotation"),
            page("KMS backends and keys", "operate/kms-keys"),
            page("Users, groups and policies", "operate/iam"),
            page("Temporary credentials and OIDC sign-in", "operate/sts"),
            page("Audit log", "operate/audit"),
            page("Metrics", "operate/metrics"),
          ],
        },
        {
          label: "Cluster",
          badge: { text: "Beta", variant: "caution" },
          items: [{ autogenerate: { directory: "docs/cluster" } }],
        },
        {
          label: "Reference",
          items: [
            page("CLI", "reference/cli"),
            page("Admin API", "reference/http-api"),
            page("S3 API", "reference/s3-api"),
            page("S3 compatibility", "reference/s3-compatibility"),
          ],
        },
        {
          label: "Project",
          items: [
            page("Benchmarks", "project/benchmarks"),
            page("Changelog", "project/changelog"),
          ],
        },
      ],
    }),
    mdx(),
  ],
  vite: {
    plugins: [tailwindcss()],
  },
});
