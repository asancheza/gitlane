const toggle = document.querySelector("#theme");
let theme = matchMedia("(prefers-color-scheme: light)").matches ? "light" : "dark";
function setTheme(next) {
  theme = next;
  document.documentElement.dataset.theme = next;
  toggle.textContent = next === "dark" ? "Light mode" : "Dark mode";
}
setTheme(theme);
toggle.addEventListener("click", () => setTheme(theme === "dark" ? "light" : "dark"));
