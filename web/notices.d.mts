import type { Plugin } from 'vite';

export interface PackageNotice {
  name: string;
  version: string;
  license: string;
  source: string;
  /** Every license file of the package, each headed by its file name. */
  texts: string[];
}

export const noticesFileName: string;
export function bundledPackages(moduleIds: Iterable<string>): PackageNotice[];
export function bundledFonts(fileNames: Iterable<string>): PackageNotice[];
export function formatNotices(packages: PackageNotice[]): string;
export function thirdPartyNotices(): Plugin;
