/**
 * This fork does not use the hosted Orchestrator cloud or web app, so its
 * builds offer no way to sign in and hide what needs an account. True in every
 * build of this repository: release, local install and dev. The tests set
 * VITE_AO_FORK_BUILD=0 (vite.renderer.config.ts, playwright.config.ts) to keep
 * covering upstream's UI.
 */
export const FORK_BUILD: boolean = import.meta.env.VITE_AO_FORK_BUILD !== "0";
