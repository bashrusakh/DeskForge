use async_speed_limit::{clock::{ManualClock, Nanoseconds}, Limiter};
use std::{future::Future, pin::Pin, task::{Context, Waker}};

fn ready<F: Future + Unpin>(future: &mut F) -> bool {
    Pin::new(future).poll(&mut Context::from_waker(Waker::noop())).is_ready()
}

#[test]
fn refund_changes_new_reservations_not_existing_deadlines() {
    for refund in [false, true] {
        let limiter = Limiter::<ManualClock>::new(1000.0);
        let mut victim = limiter.consume(1000);
        let mut waiting = limiter.consume(1000);
        assert!(!ready(&mut victim));
        assert!(!ready(&mut waiting));
        drop(victim);
        if refund {
            limiter.unconsume(1000);
        }
        let mut arriving = limiter.consume(10);
        limiter.clock().set_time(Nanoseconds(1_100_000_000));
        assert_eq!(ready(&mut arriving), refund);
        assert!(!ready(&mut waiting));
        limiter.clock().set_time(Nanoseconds(2_000_000_000));
        assert!(ready(&mut waiting));
        if !refund {
            assert!(!ready(&mut arriving));
            limiter.clock().set_time(Nanoseconds(2_100_000_000));
            assert!(ready(&mut arriving));
        }
    }
}

#[test]
fn refund_across_unlimited_to_finite_can_cancel_unrelated_debt() {
    let limiter = Limiter::<ManualClock>::new(f64::INFINITY);
    let mut uncharged = limiter.consume(1000);
    assert!(ready(&mut uncharged));
    limiter.set_speed_limit(1000.0);
    let mut waiting = limiter.consume(1000);
    assert!(!ready(&mut waiting));
    // The unlimited reservation never debited the bucket. Refunding it
    // under the finite rate nevertheless erases the other reservation.
    limiter.unconsume(1000);
    let mut arriving = limiter.consume(10);
    assert!(ready(&mut arriving));
    assert!(!ready(&mut waiting));
}
