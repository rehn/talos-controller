"use client";

import ReactMarkdown from "react-markdown";
import rehypeRaw from "rehype-raw";
import rehypeSanitize from "rehype-sanitize";
import remarkBreaks from "remark-breaks";
import remarkGfm from "remark-gfm";
import { api, type ReleaseNotes as Notes } from "@/lib/api";
import { usePoll } from "@/lib/hooks";
import { ErrorBox, Loading } from "@/components/ui";

// The first line repeats the version and date that the surrounding UI already shows.
function stripTitle(md: string): string {
  return md.replace(/^\s*##\s*\[Talos [^\n]*\n/, "");
}

// Fetched only when mounted, so callers render it once the reader opens the notes.
export function ReleaseNotes({ version }: { version: string }) {
  const notes = usePoll(
    () => api.get<Notes>(`/upgrades/release-notes?version=${encodeURIComponent(version)}`),
    0,
    [version],
  );

  if (notes.error) return <ErrorBox error={notes.error} />;
  if (!notes.data) return <Loading label="Loading release notes…" />;
  if (!notes.data.notes.trim()) return <p className="muted small">No release notes were published with this release.</p>;

  return (
    <div className="markdown">
      <ReactMarkdown
        // GitHub renders single newlines in release bodies as line breaks, and Talos
        // wraps its commit lists in <details>, so match that (sanitised) instead of
        // showing the raw tags.
        remarkPlugins={[remarkGfm, remarkBreaks]}
        rehypePlugins={[rehypeRaw, rehypeSanitize]}
        components={{
          a: ({ node: _node, ...props }) => <a {...props} target="_blank" rel="noreferrer" />,
          table: ({ node: _node, ...props }) => (
            <div className="table-wrap">
              <table {...props} />
            </div>
          ),
        }}
      >
        {stripTitle(notes.data.notes)}
      </ReactMarkdown>
    </div>
  );
}
