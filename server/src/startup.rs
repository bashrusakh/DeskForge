use hbb_common::ResultType;
use std::{fs::File, path::Path};

fn read_commands(path: &Path) -> ResultType<Vec<String>> {
    let file = File::open(path)?;
    Ok(serde_json::from_reader(file)?)
}

// The bundled launcher supplies a freshly exported snapshot on every process
// start. Direct binary invocations without this setting keep their env defaults.
pub(crate) fn load_commands() -> ResultType<Vec<String>> {
    match std::env::var_os("DESKFORGE_NATIVE_STATE_FILE") {
        Some(path) => read_commands(Path::new(&path)),
        None => Ok(Vec::new()),
    }
}
