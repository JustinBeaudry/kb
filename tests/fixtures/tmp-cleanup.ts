import { afterAll } from "bun:test";
import { removeTmpdir } from "./tmp";

// Preloaded by bunfig.toml, so this runs once, after every test file.
afterAll(removeTmpdir);
