#include "textflag.h"

// func dotAVX2(a, b []float32) float32
//
// Computes the dot product of two float32 slices using AVX2 (256-bit YMM
// registers, 8 floats per lane). Processes 16 floats per iteration with two
// independent accumulators for instruction-level parallelism, then handles
// the 8-wide and scalar tails.
TEXT ·dotAVX2(SB), NOSPLIT, $0-52
	MOVQ  a_base+0(FP), SI       // SI = &a[0]
	MOVQ  a_len+8(FP), CX        // CX = len(a)
	MOVQ  b_base+24(FP), DI      // DI = &b[0]
	MOVQ  b_len+32(FP), AX       // AX = len(b)

	// n = min(len(a), len(b))
	CMPQ  AX, CX
	JGE   min_done
	MOVQ  AX, CX
min_done:

	// Zero two accumulators for pipelining.
	VXORPS Y0, Y0, Y0            // acc0
	VXORPS Y1, Y1, Y1            // acc1

	// Main loop: 16 floats (64 bytes) per iteration.
	CMPQ  CX, $16
	JL    tail8
loop16:
	VMOVUPS 0(SI), Y2            // a[i..i+7]
	VMOVUPS 0(DI), Y3            // b[i..i+7]
	VMULPS  Y2, Y3, Y2           // Y2 = a * b
	VADDPS  Y2, Y0, Y0           // acc0 += Y2

	VMOVUPS 32(SI), Y4           // a[i+8..i+15]
	VMOVUPS 32(DI), Y5           // b[i+8..i+15]
	VMULPS  Y4, Y5, Y4           // Y4 = a * b
	VADDPS  Y4, Y1, Y1           // acc1 += Y4

	ADDQ  $64, SI
	ADDQ  $64, DI
	SUBQ  $16, CX
	CMPQ  CX, $16
	JGE   loop16

	VADDPS Y1, Y0, Y0            // merge accumulators

tail8:
	// Handle remaining 8-float chunk.
	CMPQ  CX, $8
	JL    reduce
	VMOVUPS (SI), Y2
	VMOVUPS (DI), Y3
	VMULPS  Y2, Y3, Y2
	VADDPS  Y2, Y0, Y0
	ADDQ  $32, SI
	ADDQ  $32, DI
	SUBQ  $8, CX

reduce:
	// Horizontal sum: Y0 -> scalar in X0.
	VEXTRACTF128 $1, Y0, X1      // X1 = upper 128 bits of Y0
	VADDPS X1, X0, X0            // X0 = lower + upper
	VHADDPS X0, X0, X0           // [a+b, c+d, a+b, c+d]
	VHADDPS X0, X0, X0           // [a+b+c+d, ...]

	// Handle remaining 0-7 scalar elements.
	CMPQ  CX, $0
	JE    done
scalar:
	VMOVSS (SI), X1
	VMOVSS (DI), X2
	VMULSS X1, X2, X1
	VADDSS X1, X0, X0
	ADDQ  $4, SI
	ADDQ  $4, DI
	DECQ  CX
	JNZ   scalar

done:
	MOVSS X0, ret+48(FP)
	VZEROUPPER
	RET
