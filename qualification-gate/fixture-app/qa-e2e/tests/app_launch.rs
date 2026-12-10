//! J-002: the installed app launches hidden on the owner's real data under a snapshot and restore, passes the first-run
//! agreement when it is shown, supervises its engine and answers the doctor call from the window.
use rightapp_qa_e2e::*;
use rightkit_qa::harness::Scenario;

fn app_launch_scenario(sc: &Scenario) -> Step<()> {
    let mut app = must("launch the app", App::launch(sc))?;
    must("the owner door reports health", app.assert_healthy())?;
    must("#root has rendered text", app.wait_root_text())?;
    must("reach the main view", app.enter_main_view())?;

    let platform = must("read the platform", app.text_of(PLATFORM_TEXT))?;
    if platform.trim().is_empty() {
        return Err("the native platform is not rendered".to_owned());
    }

    must(
        "run the engine doctor from the window",
        app.press(RUN_DOCTOR),
    )?;
    must(
        "the supervised engine answered",
        wait_until("the doctor output to name the engine", UI, || {
            let text = app.text_of(DOCTOR_TEXT).unwrap_or_default();
            Ok(text.contains("rightapp-engine").then_some(()))
        }),
    )?;

    must("stop the app", app.stop_checked())?;
    Ok(())
}

#[test]
fn the_app_launches_supervises_its_engine_and_answers_the_doctor_call() {
    harness()
        .expect("the QA harness")
        .scenario("journey J-002", "fast", &[PLATFORM], |sc: &Scenario| {
            check(app_launch_scenario(sc))
        })
        .require_ran();
}
