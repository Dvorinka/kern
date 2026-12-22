// Paint the right theme and motion preference before first frame - no flash.
(function () {
	var t = localStorage.getItem("kern-theme");
	if (t !== "ink" && t !== "paper") {
		t = matchMedia("(prefers-color-scheme: dark)").matches ? "ink" : "paper";
	}
	document.documentElement.dataset.theme = t;
	if (localStorage.getItem("kern-fan-motion") === "reduce") {
		document.documentElement.setAttribute("data-reduce-motion", "");
	}
	if (localStorage.getItem("kern-fan-density") === "compact") {
		document.documentElement.dataset.density = "compact";
	}
})();
