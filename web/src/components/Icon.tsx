const paths = {
  book: "M12 6C9 4 5 4 2 5v14c3-1 7-1 10 1 3-2 7-2 10-1V5c-3-1-7-1-10 1Zm0 0v14",
  layers: "m12 3 10 5-10 5L2 8Zm-10 9 10 5 10-5M2 16l10 5 10-5",
  star: "m12 2 3.1 6.6 7 1-5.1 5 1.2 7L12 18l-6.2 3.6 1.2-7-5.1-5 7-1Z",
  search: "M18 10a8 8 0 1 1-16 0 8 8 0 1 1 16 0Zm-2.3 5.7L22 22",
  history: "M3 12a9 9 0 1 0 2-5.7L3 9m0-5v5h5m4-2v5l3 2",
  grid: "M3 3h7v7H3zm11 0h7v7h-7zM3 14h7v7H3zm11 0h7v7h-7z",
  folder: "M2 7V4h7l3 3h10v13H2Zm0 4h20",
  report: "M5 3h10l4 4v14H5ZM9 10h3m-3 4h6m-6 3h6",
  settings: "M3 6h5m4 0h9M3 18h12m4 0h2M3 12h9m4 0h5M8 4h4v4H8zm4 6h4v4h-4zm3 6h4v4h-4z",
  menu: "M4 6h16M4 12h16M4 18h16",
  moon: "M21 14A9 9 0 0 1 10 3a9 9 0 1 0 11 11Z",
  sun: "M17 12a5 5 0 1 1-10 0 5 5 0 1 1 10 0ZM12 2v2m0 16v2M2 12h2m16 0h2M5 5l1 1m12 12 1 1M5 19l1-1M18 6l1-1",
  arrow: "M4 12h16m-6-6 6 6-6 6",
  external: "M10 5H4v15h15v-6M13 4h7v7m0-7L9 15",
  server: "M3 4h18v6H3zm0 10h18v6H3zM7 7h1m-1 10h1",
};
export type IconName = keyof typeof paths;
export function Icon({ name, size = 18 }: { name: IconName; size?: number }) {
  return <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor"
    strokeWidth="1.75" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><path d={paths[name]} /></svg>;
}
