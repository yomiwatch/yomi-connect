// Page glue for the Connect pages. Task 7 writes the rest of this file and
// MUST keep this part: the "Terug" button (#go-back) of the /onthoud
// refusal page is hidden in the HTML (without script it could not go back)
// and is shown here when there is a page to go back to.
const back = document.getElementById("go-back");
if (back && history.length > 1) {
  back.hidden = false;
  back.addEventListener("click", () => history.back());
}
