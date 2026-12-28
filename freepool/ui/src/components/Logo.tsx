// FreePool brand mark — concept A, layered droplet (v0.14.13).
//
// A teardrop silhouette filled with three stacked horizontal bands
// (light cyan → blue → deep blue) plus a small white highlight:
// the droplet is the "pool", the bands are the free backends pooled
// into one drop. Flat and geometric so it stays readable at 16px.
// Used in the sidebar brand lockup; the same artwork is the site
// favicon (see freepool/ui/public/favicon.svg).
import { useId } from "react";

export function Logo({ className }: { className?: string }) {
  const clipId = useId();
  return (
    <svg viewBox="0 0 24 24" className={className} role="img" aria-label="FreePool">
      <defs>
        <clipPath id={clipId}>
          <path d="M12 2.69l5.66 5.66a8 8 0 1 1-11.31 0z" />
        </clipPath>
      </defs>
      <g clipPath={`url(#${clipId})`}>
        <rect x="0" y="0" width="24" height="9" fill="#22d3ee" />
        <rect x="0" y="9" width="24" height="6.5" fill="#3b82f6" />
        <rect x="0" y="15.5" width="24" height="8.5" fill="#1e40af" />
        <ellipse
          cx="8.5"
          cy="11"
          rx="1.7"
          ry="3"
          fill="#ffffff"
          opacity="0.55"
          transform="rotate(-20 8.5 11)"
        />
      </g>
    </svg>
  );
}
