import { clsx, type ClassValue } from "clsx";
import { twMerge } from "tailwind-merge";

// twMerge 合并冲突类（如 w-full 与 w-32、mb-1 与 mb-0），以调用方传入的后置类为准。
export function cn(...inputs: ClassValue[]): string {
  return twMerge(clsx(inputs));
}
