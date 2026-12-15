import * as sigma from "sigma";
import { sigmaRenderer } from "./sigma.js";

export const createRenderer = sigmaRenderer(sigma.Sigma ?? sigma.default, settings => ({ settings }));
