import Sigma from "sigma";
import { sigmaRenderer } from "./sigma.js";

export const createRenderer = sigmaRenderer(Sigma, settings => settings);
