// Reads 72-bit DMR AMBE frames (72 bytes of 0/1 each) from stdin, writes 160 int16 per frame to stdout.
#include <stdio.h>
#include <stdint.h>
#include "mbelib.h"
static uint32_t seed = 12345;
int test_rand(void) { seed = seed * 1103515245u + 12345u; return (int)((seed >> 1) & 0x7fffffff); }
static const int rW[36] = {0,1,0,1,0,1,0,1,0,1,0,1,0,1,0,1,0,1,0,1,0,1,0,2,0,2,0,2,0,2,0,2,0,2,0,2};
static const int rX[36] = {23,10,22,9,21,8,20,7,19,6,18,5,17,4,16,3,15,2,14,1,13,0,12,10,11,9,10,8,9,7,8,6,7,5,6,4};
static const int rY[36] = {0,2,0,2,0,2,0,2,0,3,0,3,1,3,1,3,1,3,1,3,1,3,1,3,1,3,1,3,1,3,1,3,1,3,1,3};
static const int rZ[36] = {5,3,4,2,3,1,2,0,1,13,0,12,22,11,21,10,20,9,19,8,18,7,17,6,16,5,15,4,14,3,13,2,12,1,11,0};
int main(void) {
  mbe_parms cur, prev, prev_enh; mbe_initMbeParms(&cur, &prev, &prev_enh);
  unsigned char b[72]; char fr[4][24]; char d[49]; short out[160]; int e1, e2; char es[64];
  while (fread(b, 1, 72, stdin) == 72) {
    for (int i = 0; i < 4; i++) for (int j = 0; j < 24; j++) fr[i][j] = 0;
    for (int i = 0; i < 36; i++) { fr[rW[i]][rX[i]] = b[2*i]; fr[rY[i]][rZ[i]] = b[2*i+1]; }
    mbe_processAmbe3600x2450Frame(out, &e1, &e2, es, fr, d, &cur, &prev, &prev_enh, 3);
    fwrite(out, 2, 160, stdout);
  }
  return 0;
}
