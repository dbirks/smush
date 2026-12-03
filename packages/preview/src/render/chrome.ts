import type { PreviewProfile } from "../protocol/types.js";

/**
 * Preview chrome: the labelling badge required by W-02 ("label approximate,
 * not actual simulator").
 *
 * On the phone profiles the badge is a pill above the device frame. On watch
 * the screen is only 184x224 CSS px, so a wrapping 3-line pill swallowed ~80px
 * of the 224px column; there the badge collapses to one 14px line pinned
 * top-center over a 2px transparent margin (16px of chrome total) and sits
 * inside the screen column so the app content area keeps the remaining height.
 */

/** Accessible name kept identical in every profile (W-02 labelling). */
export const BANNER_ACCESSIBLE_NAME = "approximate preview — not a simulator";

/** Visible badge text on iPhone/Android (CSS uppercases it). */
export const BANNER_TEXT = BANNER_ACCESSIBLE_NAME;

/** Visible badge text on watch: one line that fits 184 CSS px at 9px. */
export const BANNER_TEXT_WATCH = "APPROX · NOT A SIMULATOR";

/** Rendered label height in the watch profile. */
export const WATCH_BANNER_HEIGHT_PX = 14;

/** Transparent margin above the watch label. */
export const WATCH_BANNER_MARGIN_PX = 2;

/** Total vertical chrome the watch badge may occupy. */
export const WATCH_CHROME_MAX_HEIGHT_PX = WATCH_BANNER_HEIGHT_PX + WATCH_BANNER_MARGIN_PX;

export interface BannerAnchors {
  container: HTMLElement;
  screen: HTMLElement;
  bezel: HTMLElement;
  viewport: HTMLElement;
}

function isWatch(profile: PreviewProfile): boolean {
  return profile === "watch";
}

export function createBanner(doc: Document): HTMLElement {
  const banner = doc.createElement("div");
  banner.className = "smush-preview-banner";
  banner.setAttribute("role", "note");
  return banner;
}

/**
 * Sets the badge text/attributes for `profile` and re-anchors it: inside the
 * device screen (above the viewport) for watch, above the device bezel for the
 * phone profiles. Always exactly one anchor, so the badge stays visible.
 */
export function applyBannerProfile(banner: HTMLElement, profile: PreviewProfile, anchors: BannerAnchors): void {
  banner.dataset["profile"] = profile;
  banner.textContent = isWatch(profile) ? BANNER_TEXT_WATCH : BANNER_TEXT;
  // Naming comes from aria-label so the compact watch text keeps the full name.
  banner.setAttribute("aria-label", BANNER_ACCESSIBLE_NAME);

  if (isWatch(profile)) {
    if (banner.parentElement !== anchors.screen || banner.nextSibling !== anchors.viewport) {
      anchors.screen.insertBefore(banner, anchors.viewport);
    }
  } else if (banner.parentElement !== anchors.container || banner.nextSibling !== anchors.bezel) {
    anchors.container.insertBefore(banner, anchors.bezel);
  }
}
