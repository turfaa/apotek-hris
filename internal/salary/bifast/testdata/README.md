`golden.txt` is the output of the reference generator (`ocbc_bifast.py`, attached
to the PRD) for the synthetic input in `bifast_test.go`, with position 1289
(DoubleCheck_CustRefNo) changed from `0` to `1` (FR-13). With that position set
back to `0`, its SHA-256 is the PRD's
`e3c0b81abe4eb45e1e048b28256445012c6242020e10478552c8fff0b9c66f68`, which the
test checks. All data in it is made up.
