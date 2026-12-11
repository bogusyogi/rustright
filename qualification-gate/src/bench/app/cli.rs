use clap::Parser;

const OWN: u64 = 1;

/// The qualification app.
#[derive(Parser)]
struct Args {
    #[arg(long, default_value = "-1[0-9]$")]
    pattern: String,
    #[arg(long, default_value_t = 30)]
    upto: u64,
}

#[tokio::main]
async fn main() {
    let args = Args::parse();
    println!("{}", engine::total(args.pattern, args.upto).await + OWN as usize - 1);
}
