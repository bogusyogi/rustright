//! J-003: the first run records the legal acceptance in the native receipt, keeps the setup progress in the settings
//! document, and is not shown again on relaunch. The owner door has no script, so the receipt and the settings are
//! read from the app's data root (covered by the snapshot), not through the app's commands.
use rightapp_qa_e2e::*;
use rightkit_qa::harness::Scenario;

const RECEIPT: &str = "legal-receipt.json";
const SETTINGS: &str = "settings.json";

fn first_run_scenario(sc: &Scenario) -> Step<()> {
    let mut app = must("launch the app", App::launch(sc))?;
    must("the owner door reports health", app.assert_healthy())?;
    must("#root has rendered text", app.wait_root_text())?;

    let gate_shown = must("read the legal gate", app.count(LEGAL_GATE))? > 0;
    if gate_shown {
        let before = must("read the receipt before agreeing", data_file(RECEIPT))?;
        if before
            .as_deref()
            .is_some_and(|text| text.contains("individual"))
        {
            return Err(
                "a receipt with an eligibility basis exists before the user agreed".to_owned(),
            );
        }
    }
    must("reach the main view", app.enter_main_view())?;

    let receipt = must("read the receipt", data_file(RECEIPT))?
        .ok_or_else(|| format!("no {RECEIPT} in the app's data root after the agreement"))?;
    if !receipt.contains("individual") {
        return Err(format!(
            "{RECEIPT} does not record the individual eligibility basis"
        ));
    }
    let settings = must("read the settings", data_file(SETTINGS))?
        .ok_or_else(|| format!("no {SETTINGS} in the app's data root after setup"))?;
    if !(settings.contains("onboarding.state") && settings.contains("legal")) {
        return Err(format!(
            "{SETTINGS} does not hold the onboarding progress with the legal step"
        ));
    }
    must("stop the app", app.stop_checked())?;

    let mut app = must("launch the app again", App::launch(sc))?;
    must(
        "the owner door reports health after the restart",
        app.assert_healthy(),
    )?;
    must(
        "the main view is shown after the restart",
        app.wait_present(PLATFORM_TEXT),
    )?;
    if must(
        "read the legal gate after the restart",
        app.count(LEGAL_GATE),
    )? > 0
    {
        return Err("the accepted agreement is shown again on relaunch".to_owned());
    }
    must("stop the app again", app.stop_checked())?;
    Ok(())
}

#[test]
fn the_first_run_agreement_is_recorded_and_not_shown_again() {
    harness()
        .expect("the QA harness")
        .scenario("journey J-003", "fast", &[PLATFORM], |sc: &Scenario| {
            check(first_run_scenario(sc))
        })
        .require_ran();
}
