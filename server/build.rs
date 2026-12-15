fn main() {
    println!("cargo:rerun-if-changed=schema.sql");
    hbb_common::gen_version();
}
